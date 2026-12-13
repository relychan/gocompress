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

	"github.com/klauspost/compress/flate"
)

const (
	// EncodingDeflate represents the deflate compression format.
	EncodingDeflate CompressionFormat = "deflate"
)

// DeflateCompressor implements the compression handler for deflate encoding.
// Encoders and decoders are pooled, so close every writer and reader it returns.
type DeflateCompressor struct{}

var _ Compressor = (*DeflateCompressor)(nil)

//nolint:gochecknoglobals // Encoders and decoders are shared across calls.
var (
	deflateWriterPool = newWriterPool(
		func(w io.Writer) (*flate.Writer, error) {
			return flate.NewWriter(w, flate.DefaultCompression)
		},
	)
	deflateReaderPool sync.Pool
)

// NewWriter will create a new compression encoder.
// Closing it returns the encoder to a pool, so it must not be used afterwards.
func (dc DeflateCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	return deflateWriterPool.Get(w)
}

// Compress the reader content with deflate encoding.
func (dc DeflateCompressor) Compress(w io.Writer, src io.Reader) (int64, error) {
	fw, err := dc.NewWriter(w)
	if err != nil {
		return 0, err
	}

	return copyAndClose(fw, src)
}

// Decompress the reader content with deflate encoding.
func (dc DeflateCompressor) Decompress(reader io.ReadCloser) (io.ReadCloser, error) {
	fr, ok := deflateReaderPool.Get().(io.ReadCloser)
	if ok {
		// Readers from flate.NewReader always implement flate.Resetter.
		err := fr.(flate.Resetter).Reset(reader, nil) //nolint:forcetypeassert
		if err != nil {
			return nil, err
		}
	} else {
		fr = flate.NewReader(reader)
	}

	return newPooledReader(fr, reader, func() {
		deflateReaderPool.Put(fr)
	}), nil
}
