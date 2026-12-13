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
	"errors"
	"io"
	"sync"
)

// ErrClosed occurs when a pooled writer or reader is used after Close.
var ErrClosed = errors.New("compression stream already closed")

// copyBufferSize matches the buffer size io.Copy allocates on every call.
const copyBufferSize = 32 << 10

var copyBufferPool = sync.Pool{ //nolint:gochecknoglobals
	New: func() any {
		buf := make([]byte, copyBufferSize)

		return &buf
	},
}

// copyBuffer is io.Copy with a pooled buffer.
func copyBuffer(dst io.Writer, src io.Reader) (int64, error) {
	buf, _ := copyBufferPool.Get().(*[]byte)
	defer copyBufferPool.Put(buf)

	return io.CopyBuffer(dst, src, *buf)
}

// resettableWriter is an encoder that can be reused with Reset.
type resettableWriter interface {
	io.WriteCloser
	Reset(w io.Writer)
	Flush() error
}

// writerPool reuses encoders, which are expensive to allocate.
type writerPool[W resettableWriter] struct {
	pool   sync.Pool
	create func(w io.Writer) (W, error)
}

func newWriterPool[W resettableWriter](create func(w io.Writer) (W, error)) *writerPool[W] {
	return &writerPool[W]{
		pool:   sync.Pool{New: nil},
		create: create,
	}
}

// Get returns an encoder that writes to dst. Closing it returns the encoder to the pool.
func (p *writerPool[W]) Get(dst io.Writer) (io.WriteCloser, error) {
	writer, ok := p.pool.Get().(W)
	if ok {
		writer.Reset(dst)
	} else {
		var err error

		writer, err = p.create(dst)
		if err != nil {
			return nil, err
		}
	}

	return &pooledWriter[W]{
		writer: writer,
		pool:   p,
		closed: false,
	}, nil
}

// pooledWriter returns its encoder to the pool on Close.
// It must not be used after Close, because the encoder may already serve another caller.
type pooledWriter[W resettableWriter] struct {
	writer W
	pool   *writerPool[W]
	closed bool
}

// Write compresses p into the underlying writer.
func (pw *pooledWriter[W]) Write(p []byte) (int, error) {
	if pw.closed {
		return 0, ErrClosed
	}

	return pw.writer.Write(p)
}

// Flush writes any pending compressed data to the underlying writer.
func (pw *pooledWriter[W]) Flush() error {
	if pw.closed {
		return ErrClosed
	}

	return pw.writer.Flush()
}

// Close flushes the remaining data, writes the stream footer and releases the encoder.
func (pw *pooledWriter[W]) Close() error {
	if pw.closed {
		return nil
	}

	pw.closed = true

	err := pw.writer.Close()
	if err != nil {
		// Drop an encoder that failed, rather than reuse it in an unknown state.
		return err
	}

	// Drop the reference to the caller's writer while the encoder sits in the pool.
	pw.writer.Reset(io.Discard)
	pw.pool.pool.Put(pw.writer)

	return nil
}

// pooledReader decodes from an original reader and releases its decoder on Close.
// It must not be used after Close, because the decoder may already serve another caller.
type pooledReader struct {
	decoder  io.Reader
	original io.ReadCloser
	release  func()
	closed   bool
}

func newPooledReader(decoder io.Reader, original io.ReadCloser, release func()) *pooledReader {
	return &pooledReader{
		decoder:  decoder,
		original: original,
		release:  release,
		closed:   false,
	}
}

// Read decompresses data into p.
func (pr *pooledReader) Read(p []byte) (int, error) {
	if pr.closed {
		return 0, ErrClosed
	}

	return pr.decoder.Read(p)
}

// Close releases the decoder first, then closes the reader it was decoding from.
func (pr *pooledReader) Close() error {
	if pr.closed {
		return nil
	}

	pr.closed = true
	pr.release()

	return pr.original.Close()
}
