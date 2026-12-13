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
type ZstdCompressor struct{}

var _ Compressor = (*ZstdCompressor)(nil)

// NewWriter will create a new compression encoder.
func (zc ZstdCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	return zstd.NewWriter(w, zstd.WithWindowSize(zstdMaxWindowSize))
}

// Compress the reader content with zstd encoding.
func (zc ZstdCompressor) Compress(w io.Writer, src io.Reader) (int64, error) {
	zw, err := zc.NewWriter(w)
	if err != nil {
		return 0, fmt.Errorf("failed to create the zstd writer: %w", err)
	}

	return copyAndClose(zw, src)
}

// Decompress the reader content with zstd encoding.
func (zc ZstdCompressor) Decompress(reader io.ReadCloser) (io.ReadCloser, error) {
	compressionReader, err := zstd.NewReader(
		reader,
		zstd.WithDecoderMaxWindow(zstdMaxWindowSize),
		// Decode synchronously, so one request cannot start several decoding goroutines.
		zstd.WithDecoderConcurrency(1),
	)
	if err != nil {
		return nil, err
	}

	return readCloserWrapper{
		CompressionReader: &zstdReader{
			Decoder: compressionReader,
		},
		OriginalReader: reader,
	}, nil
}

type zstdReader struct {
	*zstd.Decoder
}

func (zd *zstdReader) Close() error {
	zd.Decoder.Close()

	return nil
}
