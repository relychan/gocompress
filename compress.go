// Copyright 2026 RelyChan Pte. Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package gocompress wraps compressors with a generic interface.
package gocompress

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// DefaultCompressor the default compressors.
var DefaultCompressor = NewCompressors() //nolint:gochecknoglobals

// Compressor abstracts the interface for a compression handler.
type Compressor interface {
	NewWriter(w io.Writer) (io.WriteCloser, error)
	Compress(w io.Writer, src io.Reader) (int64, error)
	Decompress(reader io.ReadCloser) (io.ReadCloser, error)
}

// Compressors is a general helper for web compression.
type Compressors struct {
	acceptEncoding string
	// preferred lists the supported formats, most preferred first.
	preferred   []CompressionFormat
	compressors map[CompressionFormat]Compressor
	// maxEncodingLayers limits stacked encodings; 0 or less means no limit.
	maxEncodingLayers int
	// maxDecompressedSize limits decompressed output in bytes; 0 or less means no limit.
	maxDecompressedSize int64
}

// NewCompressors create a Compressors instance.
func NewCompressors(options ...Option) *Compressors {
	compressors := map[CompressionFormat]Compressor{
		EncodingGzip:    GzipCompressor{},
		EncodingDeflate: DeflateCompressor{},
		EncodingZstd:    ZstdCompressor{},
	}

	preferred := []CompressionFormat{EncodingZstd, EncodingGzip, EncodingDeflate}
	names := make([]string, len(preferred))

	for i, format := range preferred {
		names[i] = string(format)
	}

	c := &Compressors{
		acceptEncoding:      strings.Join(names, ", "),
		preferred:           preferred,
		compressors:         compressors,
		maxEncodingLayers:   DefaultMaxEncodingLayers,
		maxDecompressedSize: 0,
	}

	for _, option := range options {
		option(c)
	}

	return c
}

// Compress and writes compressed data by a raw content encoding value.
// When multiple encodings are used, the client must encode the data in the order listed in the header.
// For example, Content-Encoding: deflate, gzip means the data was first deflated, then gzipped.
// It returns the number of uncompressed bytes read from data.
func (c Compressors) Compress(w io.Writer, data io.Reader, encoding string) (int64, error) {
	formats, err := c.parseContentEncoding(encoding)
	if err != nil {
		return 0, err
	}

	return c.CompressFormat(w, data, formats...)
}

// CompressFormat and writes compressed data by a compression format enum.
// It returns the number of uncompressed bytes read from data.
func (c Compressors) CompressFormat(
	w io.Writer,
	data io.Reader,
	formats ...CompressionFormat,
) (int64, error) {
	if len(formats) == 0 {
		return io.Copy(w, data)
	}

	err := c.checkEncodingLayers(formats)
	if err != nil {
		return 0, err
	}

	// Benchmarks prove that the performance of synchronous compression is
	// better than io.Pipe when compressing 1 or 2 formats.
	if len(formats) <= 2 { //nolint:mnd
		return c.compressMultipleFormatsSync(w, data, formats)
	}

	return c.compressMultipleFormats(w, data, formats)
}

// Decompress reads and decompresses the reader with an equivalent content encoding.
// When multiple encodings are used, the client must decode the data in the reverse order to that listed in the header.
// For example, Content-Encoding: deflate, gzip means the data was first deflated, then gzipped.
// To decode, you must gunzip first, then inflate.
// If the encoding cannot be parsed, an error is returned and reader is left open.
// See DecompressFormat for the error behavior after parsing.
func (c Compressors) Decompress(reader io.ReadCloser, encoding string) (io.ReadCloser, error) {
	formats, err := c.parseContentEncoding(encoding)
	if err != nil {
		return nil, err
	}

	return c.DecompressFormat(reader, formats...)
}

// DecompressFormat reads and decompresses the reader with a compression format.
// Some decoders (e.g. gzip) read the stream header eagerly, so decoding may fail here.
// When an error is returned, reader and any decoders already created are closed.
// The number of formats is limited by WithMaxEncodingLayers, and the decompressed
// size by WithMaxDecompressedSize.
func (c Compressors) DecompressFormat(
	reader io.ReadCloser,
	formats ...CompressionFormat,
) (io.ReadCloser, error) {
	err := c.checkEncodingLayers(formats)
	if err != nil {
		_ = reader.Close()

		return nil, err
	}

	result := reader

	for _, format := range slices.Backward(formats) {
		if format == "" {
			continue
		}

		compressor, ok := c.compressors[format]
		if !ok {
			_ = result.Close()

			return nil, fmt.Errorf("%w: %s", ErrUnsupportedCompressionFormat, format)
		}

		next, err := compressor.Decompress(result)
		if err != nil {
			_ = result.Close()

			return nil, err
		}

		result = next
	}

	if c.maxDecompressedSize > 0 && result != reader {
		return &limitedReadCloser{
			reader:    result,
			remaining: c.maxDecompressedSize,
			err:       nil,
		}, nil
	}

	return result, nil
}

// parseContentEncoding parses a Content-Encoding value, in which the wildcard is not valid.
func (c Compressors) parseContentEncoding(encoding string) ([]CompressionFormat, error) {
	if strings.TrimSpace(encoding) == EncodingWildcard {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedCompressionFormat, EncodingWildcard)
	}

	return c.ParseSupportedEncoding(encoding)
}

func (c Compressors) compressMultipleFormats(
	w io.Writer,
	data io.Reader,
	formats []CompressionFormat,
) (int64, error) {
	compressors, err := c.lookupCompressors(formats)
	if err != nil {
		return 0, err
	}

	pr, pw := io.Pipe()

	var writer io.Writer = pw

	closers := make([]io.Closer, 0, len(compressors))

	// Close from the top-level writer down, so each layer flushes into the next one.
	closeAll := func() error {
		var errs []error

		for _, v := range slices.Backward(closers) {
			errs = append(errs, v.Close())
		}

		return errors.Join(errs...)
	}

	for _, compressor := range slices.Backward(compressors) {
		cw, err := compressor.NewWriter(writer)
		if err != nil {
			_ = closeAll()
			_ = pr.Close()
			_ = pw.Close()

			return 0, err
		}

		closers = append(closers, cw)
		writer = cw
	}

	readCount := make(chan int64, 1)

	go func() {
		n, err := io.Copy(writer, data)

		_ = pw.CloseWithError(errors.Join(err, closeAll()))

		readCount <- n
	}()

	_, err = io.Copy(w, pr)

	// Unblock the goroutine if the copy to w stopped early, then wait for it to exit.
	_ = pr.CloseWithError(err)

	return <-readCount, err
}

func (c Compressors) compressMultipleFormatsSync(
	w io.Writer,
	data io.Reader,
	formats []CompressionFormat,
) (int64, error) {
	compressors, err := c.lookupCompressors(formats)
	if err != nil {
		return 0, err
	}

	var (
		readCount int64
		src       = data
	)

	for i, compressor := range compressors {
		dst := w

		var buf *bytes.Buffer

		if i < len(compressors)-1 {
			buf = new(bytes.Buffer)
			dst = buf
		}

		n, err := compressor.Compress(dst, src)
		if i == 0 {
			readCount = n
		}

		if err != nil {
			return readCount, err
		}

		if buf != nil {
			src = buf
		}
	}

	return readCount, nil
}

// lookupCompressors resolves every format before any work starts, so an
// unsupported format fails without leaving encoders open.
func (c Compressors) lookupCompressors(formats []CompressionFormat) ([]Compressor, error) {
	compressors := make([]Compressor, len(formats))

	for i, format := range formats {
		compressor, ok := c.compressors[format]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedCompressionFormat, format)
		}

		compressors[i] = compressor
	}

	return compressors, nil
}

// copyAndClose copies src into wc, then closes wc to flush the final block.
// It returns the number of bytes read from src and the first error.
func copyAndClose(wc io.WriteCloser, src io.Reader) (int64, error) {
	n, err := io.Copy(wc, src)
	closeErr := wc.Close()

	if err != nil {
		return n, err
	}

	return n, closeErr
}

type readCloserWrapper struct {
	CompressionReader io.ReadCloser
	OriginalReader    io.ReadCloser
}

// Close releases the decoder first, then the reader it was decoding from.
func (rcw readCloserWrapper) Close() error {
	decoderErr := rcw.CompressionReader.Close()

	return errors.Join(decoderErr, rcw.OriginalReader.Close())
}

func (rcw readCloserWrapper) Read(p []byte) (int, error) {
	return rcw.CompressionReader.Read(p)
}
