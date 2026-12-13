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
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

var allCompressors = map[CompressionFormat]Compressor{
	EncodingGzip:    GzipCompressor{},
	EncodingDeflate: DeflateCompressor{},
	EncodingZstd:    ZstdCompressor{},
}

func TestPooledWriterLifecycle(t *testing.T) {
	for format, compressor := range allCompressors {
		t.Run(string(format), func(t *testing.T) {
			var buf bytes.Buffer

			writer, err := compressor.NewWriter(&buf)
			if err != nil {
				t.Fatalf("NewWriter() error: %v", err)
			}

			if _, err := writer.Write([]byte("hello ")); err != nil {
				t.Fatalf("Write() error: %v", err)
			}

			flusher, ok := writer.(interface{ Flush() error })
			if !ok {
				t.Fatal("writer does not implement Flush")
			}

			if err := flusher.Flush(); err != nil {
				t.Fatalf("Flush() error: %v", err)
			}

			if buf.Len() == 0 {
				t.Error("Flush() wrote nothing to the underlying writer")
			}

			if _, err := writer.Write([]byte("world")); err != nil {
				t.Fatalf("Write() error: %v", err)
			}

			if err := writer.Close(); err != nil {
				t.Fatalf("Close() error: %v", err)
			}

			if err := writer.Close(); err != nil {
				t.Errorf("second Close() error = %v, want nil", err)
			}

			if _, err := writer.Write([]byte("x")); !errors.Is(err, ErrClosed) {
				t.Errorf("Write() after Close error = %v, want %v", err, ErrClosed)
			}

			if err := flusher.Flush(); !errors.Is(err, ErrClosed) {
				t.Errorf("Flush() after Close error = %v, want %v", err, ErrClosed)
			}

			reader, err := compressor.NewReader(&buf)
			if err != nil {
				t.Fatalf("Decompress() error: %v", err)
			}

			got, err := io.ReadAll(reader)
			if err != nil || string(got) != "hello world" {
				t.Fatalf("ReadAll() = %q, %v; want %q", got, err, "hello world")
			}

			if err := reader.Close(); err != nil {
				t.Fatalf("Close() error: %v", err)
			}

			if err := reader.Close(); err != nil {
				t.Errorf("second Close() error = %v, want nil", err)
			}

			if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, ErrClosed) {
				t.Errorf("Read() after Close error = %v, want %v", err, ErrClosed)
			}
		})
	}
}

func TestReaderCloseOwnership(t *testing.T) {
	c := NewCompressors()

	for format, compressor := range allCompressors {
		t.Run(string(format), func(t *testing.T) {
			var compressed bytes.Buffer
			if _, err := compressWith(compressor, &compressed, strings.NewReader("data")); err != nil {
				t.Fatalf("Compress() error: %v", err)
			}

			data := compressed.Bytes()

			// A Compressor's reader releases the decoder but leaves its source open.
			source := &trackingCloser{Reader: bytes.NewReader(data)}

			reader, err := compressor.NewReader(source)
			if err != nil {
				t.Fatalf("NewReader() error: %v", err)
			}

			if err := reader.Close(); err != nil {
				t.Fatalf("Close() error: %v", err)
			}

			if source.closed {
				t.Error("Compressor reader closed its source")
			}

			// Compressors.DecompressFormat closes the original reader too.
			original := &trackingCloser{Reader: bytes.NewReader(data)}

			reader, err = c.DecompressFormat(original, format)
			if err != nil {
				t.Fatalf("DecompressFormat() error: %v", err)
			}

			// Close before reading to the end; the decoder must still be reusable.
			if err := reader.Close(); err != nil {
				t.Fatalf("Close() error: %v", err)
			}

			if !original.closed {
				t.Error("DecompressFormat reader did not close the original reader")
			}

			if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, ErrClosed) {
				t.Errorf("Read() after Close error = %v, want %v", err, ErrClosed)
			}
		})
	}
}

func TestPooledDecoderReuseAfterCorruptInput(t *testing.T) {
	c := NewCompressors()

	for format := range allCompressors {
		t.Run(string(format), func(t *testing.T) {
			var valid bytes.Buffer
			if _, err := c.CompressFormat(&valid, strings.NewReader(strings.Repeat("ok ", 1000)), format); err != nil {
				t.Fatalf("CompressFormat() error: %v", err)
			}

			// Truncated input fails mid-stream and its decoder goes back to the pool.
			truncated := valid.Bytes()[:valid.Len()/2]

			reader, err := c.DecompressFormat(io.NopCloser(bytes.NewReader(truncated)), format)
			if err == nil {
				_, err = io.ReadAll(reader)
				_ = reader.Close()
			}

			if err == nil {
				t.Fatal("expected an error for truncated input")
			}

			reader, err = c.DecompressFormat(io.NopCloser(bytes.NewReader(valid.Bytes())), format)
			if err != nil {
				t.Fatalf("DecompressFormat() error: %v", err)
			}
			defer reader.Close()

			got, err := io.ReadAll(reader)
			if err != nil || string(got) != strings.Repeat("ok ", 1000) {
				t.Fatalf("reused decoder returned %d bytes, %v", len(got), err)
			}
		})
	}
}

func TestPoolsConcurrentRoundtrip(t *testing.T) {
	c := NewCompressors()
	formats := [][]CompressionFormat{
		{EncodingGzip},
		{EncodingDeflate},
		{EncodingZstd},
		{EncodingGzip, EncodingZstd},
		{EncodingZstd, EncodingDeflate, EncodingGzip},
	}

	var wg sync.WaitGroup

	errs := make(chan error, 64)

	for worker := range 16 {
		wg.Go(func() {
			for i := range 20 {
				format := formats[(worker+i)%len(formats)]
				want := strings.Repeat(fmt.Sprintf("worker %d item %d;", worker, i), 50+i)

				var compressed bytes.Buffer
				if _, err := c.CompressFormat(&compressed, strings.NewReader(want), format...); err != nil {
					errs <- err

					return
				}

				reader, err := c.DecompressFormat(io.NopCloser(&compressed), format...)
				if err != nil {
					errs <- err

					return
				}

				got, err := io.ReadAll(reader)
				_ = reader.Close()

				if err != nil {
					errs <- err

					return
				}

				if string(got) != want {
					errs <- fmt.Errorf("worker %d item %d %v: data mismatch", worker, i, format)

					return
				}
			}
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Error(err)
	}
}

// compressWith compresses src into w with a single compressor.
func compressWith(compressor Compressor, w io.Writer, src io.Reader) (int64, error) {
	writer, err := compressor.NewWriter(w)
	if err != nil {
		return 0, err
	}

	return copyAndClose(writer, src)
}
