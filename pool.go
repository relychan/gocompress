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
	"bufio"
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

// pooledReader returns its decoder to a pool on Close. It does not close the
// reader it decodes from. It must not be used after Close, because the decoder
// may already serve another caller.
type pooledReader struct {
	decoder io.Reader
	release func()
	closed  bool
}

func newPooledReader(decoder io.Reader, release func()) *pooledReader {
	return &pooledReader{
		decoder: decoder,
		release: release,
		closed:  false,
	}
}

// Read decompresses data into p.
func (pr *pooledReader) Read(p []byte) (int, error) {
	if pr.closed {
		return 0, ErrClosed
	}

	return pr.decoder.Read(p)
}

// Close returns the decoder to the pool.
func (pr *pooledReader) Close() error {
	if pr.closed {
		return nil
	}

	pr.closed = true
	pr.release()

	return nil
}

// byteReader is what flate and gzip decoders read from without adding their own buffer.
type byteReader interface {
	io.Reader
	io.ByteReader
}

// decoderInput sits between a pooled decoder and its source, so that the source
// can be detached when the decoder goes back to the pool. Decoders keep their
// input until their next Reset, which would otherwise keep a request body and
// its buffers alive for as long as the decoder waits in the pool.
//
// The decoder always gets an io.ByteReader from attach, so flate and gzip never
// wrap the input in a buffer of their own that could hold on to the source.
type decoderInput struct {
	source     sourceReader
	byteSource byteSourceReader
	// buffered reads from source. It is created once and reused.
	buffered *bufio.Reader
}

func newDecoderInput() decoderInput {
	return decoderInput{
		source:     sourceReader{reader: nil},
		byteSource: byteSourceReader{reader: nil, byteReader: nil},
		buffered:   nil,
	}
}

// attach points the input at r and returns the reader to give the decoder.
// A source that implements io.ByteReader is read directly, so the decoder stops
// exactly at the end of its stream; any other source is buffered.
//
//nolint:ireturn // The decoder needs an io.ByteReader; which one depends on r.
func (in *decoderInput) attach(r io.Reader) byteReader {
	if br, ok := r.(io.ByteReader); ok {
		in.byteSource = byteSourceReader{reader: r, byteReader: br}

		return &in.byteSource
	}

	in.source.reader = r

	if in.buffered == nil {
		in.buffered = bufio.NewReader(&in.source)
	} else {
		in.buffered.Reset(&in.source)
	}

	return in.buffered
}

// detach drops every reference to the source and any data buffered from it.
func (in *decoderInput) detach() {
	in.source.reader = nil
	in.byteSource = byteSourceReader{reader: nil, byteReader: nil}

	if in.buffered != nil {
		in.buffered.Reset(&in.source)
	}
}

// sourceReader forwards reads to the attached source, and reports EOF once detached.
type sourceReader struct {
	reader io.Reader
}

func (s *sourceReader) Read(p []byte) (int, error) {
	if s.reader == nil {
		return 0, io.EOF
	}

	return s.reader.Read(p)
}

// byteSourceReader forwards reads and byte reads to a source that supports both.
type byteSourceReader struct {
	reader     io.Reader
	byteReader io.ByteReader
}

func (s *byteSourceReader) Read(p []byte) (int, error) {
	if s.reader == nil {
		return 0, io.EOF
	}

	return s.reader.Read(p)
}

func (s *byteSourceReader) ReadByte() (byte, error) {
	if s.byteReader == nil {
		return 0, io.EOF
	}

	return s.byteReader.ReadByte()
}
