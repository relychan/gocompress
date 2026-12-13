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

	"github.com/klauspost/compress/zstd"
)

const (
	// EncodingZstd represents the Zstandard compression format.
	EncodingZstd CompressionFormat = "zstd"

	// zstdMaxWindowSize is the largest window allowed for the "zstd" content encoding.
	// RFC 9659 requires encoders to stay within 8 MiB and lets decoders reject larger
	// windows. Without it, a stream can make the decoder allocate up to 512 MiB.
	zstdMaxWindowSize = 8 << 20
)

// ZstdCompressor implements the compression handler for zstandard encoding.
// Encoders and decoders are pooled, so close every writer and reader it returns.
type ZstdCompressor struct{}

var _ Compressor = (*ZstdCompressor)(nil)

//nolint:gochecknoglobals // Encoders and decoders are shared across calls.
var (
	zstdWriterPool = newWriterPool(
		func(w io.Writer) (*zstd.Encoder, error) {
			encoder, err := zstd.NewWriter(
				w,
				zstd.WithWindowSize(zstdMaxWindowSize),
				// Encode synchronously: each HTTP body is its own stream, and the
				// default starts GOMAXPROCS goroutines per encoder.
				zstd.WithEncoderConcurrency(1),
			)
			if err != nil {
				return nil, fmt.Errorf("failed to create the zstd writer: %w", err)
			}

			return encoder, nil
		},
	)
	zstdReaderPool sync.Pool
)

// NewWriter will create a new compression encoder.
// Closing it returns the encoder to a pool, so it must not be used afterwards.
func (zc ZstdCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	return zstdWriterPool.Get(w)
}

// Compress the reader content with zstd encoding.
func (zc ZstdCompressor) Compress(w io.Writer, src io.Reader) (int64, error) {
	zw, err := zc.NewWriter(w)
	if err != nil {
		return 0, err
	}

	return copyAndClose(zw, src)
}

// Decompress the reader content with zstd encoding.
func (zc ZstdCompressor) Decompress(reader io.ReadCloser) (io.ReadCloser, error) {
	decoder, ok := zstdReaderPool.Get().(*zstd.Decoder)
	if ok {
		err := decoder.Reset(reader)
		if err != nil {
			return nil, err
		}
	} else {
		var err error

		decoder, err = zstd.NewReader(
			reader,
			zstd.WithDecoderMaxWindow(zstdMaxWindowSize),
			// Decode synchronously, so one request cannot start several decoding goroutines.
			zstd.WithDecoderConcurrency(1),
		)
		if err != nil {
			return nil, err
		}
	}

	return newPooledReader(decoder, reader, func() {
		// Reset(nil) drops the reference to the input while the decoder sits in the pool.
		_ = decoder.Reset(nil)
		zstdReaderPool.Put(decoder)
	}), nil
}
