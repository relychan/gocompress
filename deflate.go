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

	"github.com/klauspost/compress/flate"
)

// EncodingDeflate represents the deflate compression format.
const EncodingDeflate CompressionFormat = "deflate"

// DeflateCompressor compresses with deflate. The zero value uses the default level;
// use NewDeflateCompressor for another level. Encoders and decoders are pooled, so
// close every writer and reader it returns, and do not use them after Close.
type DeflateCompressor struct {
	writers *writerPool[*flate.Writer]
}

var _ Compressor = (*DeflateCompressor)(nil)

//nolint:gochecknoglobals // Encoders and decoders are shared across calls.
var (
	defaultDeflateWriters = newDeflateWriterPool(flate.DefaultCompression)
	deflateReaderPool     sync.Pool
)

func newDeflateWriterPool(level int) *writerPool[*flate.Writer] {
	return newWriterPool(func(w io.Writer) (*flate.Writer, error) {
		return flate.NewWriter(w, level)
	})
}

// NewDeflateCompressor returns a deflate compressor with a compression level from
// flate.HuffmanOnly (-2) to flate.BestCompression (9), or flate.DefaultCompression (-1).
// Register it with WithCompressor(EncodingDeflate, compressor).
func NewDeflateCompressor(level int) (DeflateCompressor, error) {
	writers := newDeflateWriterPool(level)

	// Create the first encoder now, to validate the level.
	writer, err := writers.Get(io.Discard)
	if err != nil {
		return DeflateCompressor{
			writers: nil,
		}, fmt.Errorf(
			"%w: %w",
			ErrInvalidCompressionLevel,
			err,
		)
	}

	_ = writer.Close()

	return DeflateCompressor{writers: writers}, nil
}

// NewWriter returns a deflate encoder that writes to w.
func (dc DeflateCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	if dc.writers == nil {
		return defaultDeflateWriters.Get(w)
	}

	return dc.writers.Get(w)
}

// NewReader returns a deflate decoder that reads from r.
func (dc DeflateCompressor) NewReader(r io.Reader) (io.ReadCloser, error) {
	entry, ok := deflateReaderPool.Get().(*deflateDecoder)
	if !ok {
		entry = &deflateDecoder{reader: nil, input: newDecoderInput()}
	}

	input := entry.input.attach(r)

	if entry.reader == nil {
		entry.reader = flate.NewReader(input)
	} else {
		// Readers from flate.NewReader always implement flate.Resetter.
		err := entry.reader.(flate.Resetter).Reset(input, nil) //nolint:forcetypeassert
		if err != nil {
			entry.release()

			return nil, err
		}
	}

	return newPooledReader(entry.reader, entry.release), nil
}

// deflateDecoder is a pooled deflate reader with the input it reads through.
type deflateDecoder struct {
	reader io.ReadCloser
	input  decoderInput
}

// release detaches the source, so the pool does not keep it alive, and pools the decoder.
func (d *deflateDecoder) release() {
	d.input.detach()
	deflateReaderPool.Put(d)
}
