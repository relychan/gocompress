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

	compressors, err := c.lookupCompressors(formats)
	if err != nil {
		return 0, err
	}

	if len(compressors) == 1 {
		return compressors[0].Compress(w, data)
	}

	return compressChain(w, data, compressors)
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

// compressChain streams data through every encoder in one pass, without buffering
// intermediate results or starting goroutines. The first format is applied first,
// so it is the innermost writer and the last format writes to w.
func compressChain(w io.Writer, data io.Reader, compressors []Compressor) (int64, error) {
	writers := make([]io.WriteCloser, 0, len(compressors))

	// Close from the first format outwards, so each layer flushes into the next one.
	closeAll := func() error {
		var errs []error

		for _, writer := range slices.Backward(writers) {
			errs = append(errs, writer.Close())
		}

		return errors.Join(errs...)
	}

	dst := w

	for _, compressor := range slices.Backward(compressors) {
		writer, err := compressor.NewWriter(dst)
		if err != nil {
			_ = closeAll()

			return 0, err
		}

		writers = append(writers, writer)
		dst = writer
	}

	n, err := copyBuffer(dst, data)
	closeErr := closeAll()

	if err != nil {
		return n, err
	}

	return n, closeErr
}

// lookupCompressors resolves every format before any encoder is created, so an
// unsupported format fails without allocating anything.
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
	n, err := copyBuffer(wc, src)
	closeErr := wc.Close()

	if err != nil {
		return n, err
	}

	return n, closeErr
}
