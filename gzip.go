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

package gocompress

import (
	"io"
	"sync"

	"github.com/klauspost/compress/gzip"
)

const (
	// EncodingGzip represents the gzip compression format.
	EncodingGzip CompressionFormat = "gzip"
)

// GzipCompressor implements the compression handler for gzip encoding.
// Encoders and decoders are pooled, so close every writer and reader it returns.
type GzipCompressor struct{}

var _ Compressor = (*GzipCompressor)(nil)

//nolint:gochecknoglobals // Encoders and decoders are shared across calls.
var (
	gzipWriterPool = newWriterPool(
		func(w io.Writer) (*gzip.Writer, error) {
			return gzip.NewWriter(w), nil
		},
	)
	gzipReaderPool sync.Pool
)

// NewWriter will create a new compression encoder.
// Closing it returns the encoder to a pool, so it must not be used afterwards.
func (gc GzipCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	return gzipWriterPool.Get(w)
}

// Compress the reader content with gzip encoding.
func (gc GzipCompressor) Compress(w io.Writer, src io.Reader) (int64, error) {
	zw, err := gc.NewWriter(w)
	if err != nil {
		return 0, err
	}

	return copyAndClose(zw, src)
}

// Decompress the reader content with gzip encoding.
// The gzip header is read immediately, so an invalid stream fails here.
func (gc GzipCompressor) Decompress(reader io.ReadCloser) (io.ReadCloser, error) {
	zr, ok := gzipReaderPool.Get().(*gzip.Reader)
	if ok {
		err := zr.Reset(reader)
		if err != nil {
			gzipReaderPool.Put(zr)

			return nil, err
		}
	} else {
		var err error

		zr, err = gzip.NewReader(reader)
		if err != nil {
			return nil, err
		}
	}

	return newPooledReader(zr, reader, func() {
		gzipReaderPool.Put(zr)
	}), nil
}
