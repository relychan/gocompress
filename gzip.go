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
	"fmt"
	"io"
	"sync"

	"github.com/klauspost/compress/gzip"
)

// EncodingGzip represents the gzip compression format.
const EncodingGzip CompressionFormat = "gzip"

// GzipCompressor compresses with gzip. The zero value uses the default level;
// use NewGzipCompressor for another level. Encoders and decoders are pooled, so
// close every writer and reader it returns, and do not use them after Close.
type GzipCompressor struct {
	writers *writerPool[*gzip.Writer]
}

var _ Compressor = (*GzipCompressor)(nil)

//nolint:gochecknoglobals // Encoders and decoders are shared across calls.
var (
	defaultGzipWriters = newGzipWriterPool(gzip.DefaultCompression)
	gzipReaderPool     sync.Pool
)

func newGzipWriterPool(level int) *writerPool[*gzip.Writer] {
	return newWriterPool(func(w io.Writer) (*gzip.Writer, error) {
		return gzip.NewWriterLevel(w, level)
	})
}

// NewGzipCompressor returns a gzip compressor with a compression level from
// gzip.HuffmanOnly (-2) to gzip.BestCompression (9), or gzip.DefaultCompression (-1).
// Register it with WithCompressor(EncodingGzip, compressor).
func NewGzipCompressor(level int) (GzipCompressor, error) {
	writers := newGzipWriterPool(level)

	// Create the first encoder now, to validate the level.
	writer, err := writers.Get(io.Discard)
	if err != nil {
		return GzipCompressor{writers: nil}, fmt.Errorf("%w: %w", ErrInvalidCompressionLevel, err)
	}

	_ = writer.Close()

	return GzipCompressor{writers: writers}, nil
}

// NewWriter returns a gzip encoder that writes to w.
func (gc GzipCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	if gc.writers == nil {
		return defaultGzipWriters.Get(w)
	}

	return gc.writers.Get(w)
}

// NewReader returns a gzip decoder that reads from r.
// The gzip header is read immediately, so an invalid stream fails here.
func (gc GzipCompressor) NewReader(r io.Reader) (io.ReadCloser, error) {
	zr, ok := gzipReaderPool.Get().(*gzip.Reader)
	if ok {
		err := zr.Reset(r)
		if err != nil {
			gzipReaderPool.Put(zr)

			return nil, err
		}
	} else {
		var err error

		zr, err = gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
	}

	return newPooledReader(zr, func() {
		gzipReaderPool.Put(zr)
	}), nil
}
