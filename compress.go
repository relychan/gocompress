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

// Package gocompress compresses and decompresses HTTP bodies with gzip, deflate
// and zstd, and negotiates encodings from Accept-Encoding and Content-Encoding headers.
package gocompress

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Default is a Compressors instance with the built-in formats and default limits.
var Default = NewCompressors() //nolint:gochecknoglobals

// Compressor creates encoders and decoders for one compression format.
// Implementations must be safe for concurrent use.
type Compressor interface {
	// NewWriter returns an encoder that writes compressed data to w.
	// Closing it flushes the remaining data; it does not close w.
	NewWriter(w io.Writer) (io.WriteCloser, error)
	// NewReader returns a decoder that reads compressed data from r.
	// Closing it releases the decoder; it does not close r.
	NewReader(r io.Reader) (io.ReadCloser, error)
}

// Compressors compresses and decompresses data with a set of registered formats.
// It is safe for concurrent use.
type Compressors struct {
	acceptEncoding string
	// preferred lists the registered formats, most preferred first.
	preferred   []CompressionFormat
	compressors map[CompressionFormat]Compressor
	// maxEncodingLayers limits stacked encodings; 0 or less means no limit.
	maxEncodingLayers int
	// maxDecompressedSize limits decompressed output in bytes; 0 or less means no limit.
	maxDecompressedSize int64
}

// NewCompressors creates a Compressors instance with zstd, gzip and deflate,
// in that order of preference. Options can add formats, replace them or change the order.
func NewCompressors(options ...Option) *Compressors {
	settings := compressorsSettings{
		compressors: map[CompressionFormat]Compressor{
			EncodingZstd:    ZstdCompressor{writers: defaultZstdWriters},
			EncodingGzip:    GzipCompressor{writers: defaultGzipWriters},
			EncodingDeflate: DeflateCompressor{writers: defaultDeflateWriters},
		},
		registered:          []CompressionFormat{EncodingZstd, EncodingGzip, EncodingDeflate},
		preferredOrder:      nil,
		maxEncodingLayers:   DefaultMaxEncodingLayers,
		maxDecompressedSize: 0,
	}

	for _, option := range options {
		option(&settings)
	}

	preferred := settings.resolveOrder()
	names := make([]string, len(preferred))

	for i, format := range preferred {
		names[i] = string(format)
	}

	return &Compressors{
		acceptEncoding:      strings.Join(names, ", "),
		preferred:           preferred,
		compressors:         settings.compressors,
		maxEncodingLayers:   settings.maxEncodingLayers,
		maxDecompressedSize: settings.maxDecompressedSize,
	}
}

// Formats returns the registered formats, most preferred first.
func (c Compressors) Formats() []CompressionFormat {
	return slices.Clone(c.preferred)
}

// Supports reports whether the format is registered.
func (c Compressors) Supports(format CompressionFormat) bool {
	_, ok := c.compressors[format]

	return ok
}

// AcceptEncoding returns a value for the Accept-Encoding header that lists the
// registered formats, most preferred first.
func (c Compressors) AcceptEncoding() string {
	return c.acceptEncoding
}

// Compress writes data to w, compressed as described by a Content-Encoding value.
// Encodings are applied in the order they are listed: "deflate, gzip" means the data
// is deflated first, then gzipped. See ParseContentEncoding for the accepted syntax.
// It returns the number of uncompressed bytes read from data.
func (c Compressors) Compress(w io.Writer, data io.Reader, contentEncoding string) (int64, error) {
	formats, err := c.ParseContentEncoding(contentEncoding)
	if err != nil {
		return 0, err
	}

	return c.CompressFormat(w, data, formats...)
}

// CompressFormat writes data to w, compressed with the formats in the order given.
// Empty and identity formats are skipped. With no other formats, data is copied unchanged.
// It returns the number of uncompressed bytes read from data.
func (c Compressors) CompressFormat(
	w io.Writer,
	data io.Reader,
	formats ...CompressionFormat,
) (int64, error) {
	writer, err := c.NewWriter(w, formats...)
	if err != nil {
		return 0, err
	}

	return copyAndClose(writer, data)
}

// NewWriter returns a writer that compresses with the formats in the order given,
// and writes the result to w. Every layer streams into the next, so nothing is
// buffered beyond each encoder's own window. Close must be called to write the
// final blocks; it does not close w. Empty and identity formats are skipped, so
// the format from Negotiate can be passed as is. With no other formats, the
// writer passes data through.
func (c Compressors) NewWriter(w io.Writer, formats ...CompressionFormat) (io.WriteCloser, error) {
	layers, err := c.validateFormats(formats)
	if err != nil {
		return nil, err
	}

	if layers == 0 {
		return nopWriteCloser{Writer: w}, nil
	}

	// The last format writes to w, so create the writers from the outside in.
	writers := make([]io.WriteCloser, 0, layers)
	dst := w

	for _, format := range slices.Backward(formats) {
		if isNoOpFormat(format) {
			continue
		}

		writer, err := c.compressors[format].NewWriter(dst)
		if err != nil {
			_ = closeWritersTopDown(writers)

			return nil, err
		}

		if layers == 1 {
			return writer, nil
		}

		writers = append(writers, writer)
		dst = writer
	}

	return &chainWriter{writers: writers}, nil
}

// Decompress returns a reader that decodes reader as described by a Content-Encoding
// value. Encodings are removed in the reverse order to that listed: "deflate, gzip"
// is gunzipped first, then inflated. See ParseContentEncoding for the accepted syntax.
// If the value cannot be parsed, an error is returned and reader is left open.
// See DecompressFormat for the error behavior after parsing.
func (c Compressors) Decompress(
	reader io.ReadCloser,
	contentEncoding string,
) (io.ReadCloser, error) {
	formats, err := c.ParseContentEncoding(contentEncoding)
	if err != nil {
		return nil, err
	}

	return c.DecompressFormat(reader, formats...)
}

// DecompressFormat returns a reader that decodes reader with the formats, removing
// the last format first. Empty and identity formats are skipped. With no other formats, reader is
// returned as is. Closing the result releases every decoder and closes reader.
//
// Some decoders (e.g. gzip) read the stream header immediately, so decoding may fail here.
// When an error is returned, reader and any decoders already created are closed.
// The number of formats is limited by WithMaxEncodingLayers, and the decompressed
// size by WithMaxDecompressedSize.
func (c Compressors) DecompressFormat(
	reader io.ReadCloser,
	formats ...CompressionFormat,
) (io.ReadCloser, error) {
	layers, err := c.validateFormats(formats)
	if err != nil {
		_ = reader.Close()

		return nil, err
	}

	if layers == 0 {
		return reader, nil
	}

	result := &chainReader{
		reader:   nil,
		decoders: nil,
		inline:   [inlineDecoders]io.ReadCloser{},
		original: reader,
		closed:   false,
	}
	// Common cases fit in the inline array, saving an allocation.
	result.decoders = result.inline[:0]

	var current io.Reader = reader

	for _, format := range slices.Backward(formats) {
		if isNoOpFormat(format) {
			continue
		}

		decoder, err := c.compressors[format].NewReader(current)
		if err != nil {
			_ = closeReadersTopDown(result.decoders)
			_ = reader.Close()

			return nil, err
		}

		result.decoders = append(result.decoders, decoder)
		current = decoder
	}

	if c.maxDecompressedSize > 0 {
		current = &limitedReader{
			reader:    current,
			remaining: c.maxDecompressedSize,
			err:       nil,
		}
	}

	result.reader = current

	return result, nil
}

// validateFormats checks every format before any encoder or decoder is created,
// so an unsupported format or too many layers fail without allocating anything.
// It returns the number of formats that encode, excluding empty and identity ones.
func (c Compressors) validateFormats(formats []CompressionFormat) (int, error) {
	err := c.checkEncodingLayers(formats)
	if err != nil {
		return 0, err
	}

	layers := 0

	for _, format := range formats {
		if isNoOpFormat(format) {
			continue
		}

		if _, ok := c.compressors[format]; !ok {
			return 0, fmt.Errorf("%w: %s", ErrUnsupportedCompressionFormat, format)
		}

		layers++
	}

	return layers, nil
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

// nopWriteCloser passes writes through and does nothing on Close.
type nopWriteCloser struct {
	io.Writer
}

// Close does nothing.
func (nopWriteCloser) Close() error {
	return nil
}

// chainWriter writes through stacked encoders. writers[0] writes to the destination,
// and the last writer receives the data.
type chainWriter struct {
	writers []io.WriteCloser
}

// Write compresses p through every layer.
func (cw *chainWriter) Write(p []byte) (int, error) {
	return cw.writers[len(cw.writers)-1].Write(p)
}

// Flush pushes pending data through every layer to the destination.
// Layers that cannot flush are skipped.
func (cw *chainWriter) Flush() error {
	for _, writer := range slices.Backward(cw.writers) {
		if flusher, ok := writer.(interface{ Flush() error }); ok {
			err := flusher.Flush()
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// Close closes every layer, from the one receiving data to the one writing to the
// destination, so each layer's final block is written into the next.
func (cw *chainWriter) Close() error {
	return closeWritersTopDown(cw.writers)
}

func closeWritersTopDown(writers []io.WriteCloser) error {
	var errs []error

	for _, writer := range slices.Backward(writers) {
		errs = append(errs, writer.Close())
	}

	return errors.Join(errs...)
}

// inlineDecoders is how many decoders a chainReader holds without a separate allocation.
const inlineDecoders = 2

// chainReader reads through stacked decoders and closes them, then the original reader.
type chainReader struct {
	reader   io.Reader
	decoders []io.ReadCloser
	inline   [inlineDecoders]io.ReadCloser
	original io.ReadCloser
	closed   bool
}

// Read decompresses data into p.
func (cr *chainReader) Read(p []byte) (int, error) {
	if cr.closed {
		return 0, ErrClosed
	}

	return cr.reader.Read(p)
}

// Close releases every decoder, then closes the original reader.
func (cr *chainReader) Close() error {
	if cr.closed {
		return nil
	}

	cr.closed = true

	return errors.Join(closeReadersTopDown(cr.decoders), cr.original.Close())
}

func closeReadersTopDown(readers []io.ReadCloser) error {
	var errs []error

	for _, reader := range slices.Backward(readers) {
		errs = append(errs, reader.Close())
	}

	return errors.Join(errs...)
}
