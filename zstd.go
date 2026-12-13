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

	zstdMinLevel = 1
	zstdMaxLevel = 22
)

// ZstdCompressor compresses with Zstandard. The zero value uses the default level;
// use NewZstdCompressor for another level. Encoders and decoders are pooled, so
// close every writer and reader it returns, and do not use them after Close.
type ZstdCompressor struct {
	writers *writerPool[*zstd.Encoder]
}

var _ Compressor = (*ZstdCompressor)(nil)

//nolint:gochecknoglobals // Encoders and decoders are shared across calls.
var (
	defaultZstdWriters = newZstdWriterPool(zstd.SpeedDefault)
	zstdReaderPool     sync.Pool
)

func newZstdWriterPool(level zstd.EncoderLevel) *writerPool[*zstd.Encoder] {
	return newWriterPool(func(w io.Writer) (*zstd.Encoder, error) {
		encoder, err := zstd.NewWriter(
			w,
			zstd.WithEncoderLevel(level),
			zstd.WithWindowSize(zstdMaxWindowSize),
			// Encode synchronously: each HTTP body is its own stream, and the
			// default starts GOMAXPROCS goroutines per encoder.
			zstd.WithEncoderConcurrency(1),
		)
		if err != nil {
			return nil, fmt.Errorf("failed to create the zstd writer: %w", err)
		}

		return encoder, nil
	})
}

// NewZstdCompressor returns a zstd compressor with a standard zstd level from 1 to 22.
// The encoder supports four speeds, so levels are mapped to the closest one, as
// zstd.EncoderLevelFromZstd does. Register it with WithCompressor(EncodingZstd, compressor).
func NewZstdCompressor(level int) (ZstdCompressor, error) {
	if level < zstdMinLevel || level > zstdMaxLevel {
		return ZstdCompressor{writers: nil}, fmt.Errorf(
			"%w: zstd level must be between %d and %d, got %d",
			ErrInvalidCompressionLevel,
			zstdMinLevel,
			zstdMaxLevel,
			level,
		)
	}

	return ZstdCompressor{
		writers: newZstdWriterPool(zstd.EncoderLevelFromZstd(level)),
	}, nil
}

// NewWriter returns a zstd encoder that writes to w.
func (zc ZstdCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	if zc.writers == nil {
		return defaultZstdWriters.Get(w)
	}

	return zc.writers.Get(w)
}

// NewReader returns a zstd decoder that reads from r.
func (zc ZstdCompressor) NewReader(r io.Reader) (io.ReadCloser, error) {
	decoder, ok := zstdReaderPool.Get().(*zstd.Decoder)
	if ok {
		err := decoder.Reset(r)
		if err != nil {
			return nil, err
		}
	} else {
		var err error

		decoder, err = zstd.NewReader(
			r,
			zstd.WithDecoderMaxWindow(zstdMaxWindowSize),
			// Decode synchronously, so one request cannot start several decoding goroutines.
			zstd.WithDecoderConcurrency(1),
			// Always stream. Otherwise inputs with Bytes() and Len() under 128 KiB, such as
			// *bytes.Buffer, are fully decoded into memory up front, before
			// WithMaxDecompressedSize can stop a decompression bomb.
			zstd.WithDecodeBuffersBelow(0),
		)
		if err != nil {
			return nil, err
		}
	}

	return newPooledReader(decoder, func() {
		// Reset(nil) drops the reference to the input while the decoder sits in the pool.
		_ = decoder.Reset(nil)
		zstdReaderPool.Put(decoder)
	}), nil
}
