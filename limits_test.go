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
	"crypto/rand"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func stackedGzip(n int) []CompressionFormat {
	formats := make([]CompressionFormat, n)
	for i := range formats {
		formats[i] = EncodingGzip
	}

	return formats
}

func TestMaxEncodingLayers(t *testing.T) {
	testData := "hello layers"

	t.Run("default allows the limit", func(t *testing.T) {
		c := NewCompressors()
		formats := stackedGzip(DefaultMaxEncodingLayers)

		var compressed bytes.Buffer
		if _, err := c.CompressFormat(&compressed, strings.NewReader(testData), formats...); err != nil {
			t.Fatalf("CompressFormat() error: %v", err)
		}

		reader, err := c.DecompressFormat(io.NopCloser(&compressed), formats...)
		if err != nil {
			t.Fatalf("DecompressFormat() error: %v", err)
		}
		defer reader.Close()

		got, err := io.ReadAll(reader)
		if err != nil || string(got) != testData {
			t.Fatalf("roundtrip = %q, %v; want %q", got, err, testData)
		}
	})

	t.Run("default rejects one more than the limit", func(t *testing.T) {
		c := NewCompressors()
		formats := stackedGzip(DefaultMaxEncodingLayers + 1)

		_, err := c.CompressFormat(&bytes.Buffer{}, strings.NewReader(testData), formats...)
		if !errors.Is(err, ErrTooManyEncodingLayers) {
			t.Errorf("CompressFormat() error = %v, want %v", err, ErrTooManyEncodingLayers)
		}

		reader := &trackingCloser{Reader: strings.NewReader("")}

		_, err = c.DecompressFormat(reader, formats...)
		if !errors.Is(err, ErrTooManyEncodingLayers) {
			t.Errorf("DecompressFormat() error = %v, want %v", err, ErrTooManyEncodingLayers)
		}

		if !reader.closed {
			t.Error("DecompressFormat() did not close the reader on error")
		}

		header := strings.Repeat("gzip, ", DefaultMaxEncodingLayers) + "gzip"

		_, err = c.Decompress(io.NopCloser(strings.NewReader("")), header)
		if !errors.Is(err, ErrTooManyEncodingLayers) {
			t.Errorf("Decompress(%q) error = %v, want %v", header, err, ErrTooManyEncodingLayers)
		}
	})

	t.Run("empty formats do not count", func(t *testing.T) {
		c := NewCompressors(WithMaxEncodingLayers(1))

		var compressed bytes.Buffer
		if _, err := c.CompressFormat(&compressed, strings.NewReader(testData), EncodingGzip); err != nil {
			t.Fatalf("CompressFormat() error: %v", err)
		}

		_, err := c.DecompressFormat(io.NopCloser(&compressed), "", EncodingGzip, "")
		if err != nil {
			t.Fatalf("DecompressFormat() error: %v", err)
		}
	})

	t.Run("custom limit", func(t *testing.T) {
		c := NewCompressors(WithMaxEncodingLayers(1))

		_, err := c.CompressFormat(&bytes.Buffer{}, strings.NewReader(testData), stackedGzip(2)...)
		if !errors.Is(err, ErrTooManyEncodingLayers) {
			t.Errorf("CompressFormat() error = %v, want %v", err, ErrTooManyEncodingLayers)
		}
	})

	t.Run("zero disables the limit", func(t *testing.T) {
		c := NewCompressors(WithMaxEncodingLayers(0))

		_, err := c.CompressFormat(&bytes.Buffer{}, strings.NewReader(testData), stackedGzip(8)...)
		if err != nil {
			t.Errorf("CompressFormat() error: %v", err)
		}
	})
}

func TestMaxDecompressedSize(t *testing.T) {
	testData := strings.Repeat("a", 1000)

	compress := func(t *testing.T, data string, formats ...CompressionFormat) []byte {
		t.Helper()

		var buf bytes.Buffer
		if _, err := NewCompressors().CompressFormat(&buf, strings.NewReader(data), formats...); err != nil {
			t.Fatalf("CompressFormat() error: %v", err)
		}

		return buf.Bytes()
	}

	for _, format := range []CompressionFormat{EncodingGzip, EncodingDeflate, EncodingZstd} {
		t.Run(string(format), func(t *testing.T) {
			compressed := compress(t, testData, format)

			t.Run("exactly at the limit", func(t *testing.T) {
				c := NewCompressors(WithMaxDecompressedSize(int64(len(testData))))

				reader, err := c.DecompressFormat(io.NopCloser(bytes.NewReader(compressed)), format)
				if err != nil {
					t.Fatalf("DecompressFormat() error: %v", err)
				}
				defer reader.Close()

				got, err := io.ReadAll(reader)
				if err != nil || string(got) != testData {
					t.Fatalf("ReadAll() = %d bytes, %v; want %d bytes", len(got), err, len(testData))
				}
			})

			t.Run("over the limit", func(t *testing.T) {
				limit := int64(len(testData) - 1)
				c := NewCompressors(WithMaxDecompressedSize(limit))

				reader, err := c.DecompressFormat(io.NopCloser(bytes.NewReader(compressed)), format)
				if err != nil {
					t.Fatalf("DecompressFormat() error: %v", err)
				}
				defer reader.Close()

				got, err := io.ReadAll(reader)
				if !errors.Is(err, ErrDecompressedSizeExceeded) {
					t.Fatalf("ReadAll() error = %v, want %v", err, ErrDecompressedSizeExceeded)
				}

				if int64(len(got)) != limit {
					t.Errorf("ReadAll() returned %d bytes, want %d", len(got), limit)
				}
			})
		})
	}

	t.Run("stops a decompression bomb", func(t *testing.T) {
		// 64 MiB of zeros compresses to a few KiB per layer.
		bomb := compress(t, string(make([]byte, 64<<20)), EncodingGzip, EncodingGzip)
		c := NewCompressors(WithMaxDecompressedSize(1 << 20))

		reader, err := c.DecompressFormat(io.NopCloser(bytes.NewReader(bomb)), EncodingGzip, EncodingGzip)
		if err != nil {
			t.Fatalf("DecompressFormat() error: %v", err)
		}
		defer reader.Close()

		n, err := io.Copy(io.Discard, reader)
		if !errors.Is(err, ErrDecompressedSizeExceeded) {
			t.Fatalf("Copy() error = %v, want %v", err, ErrDecompressedSizeExceeded)
		}

		if n != 1<<20 {
			t.Errorf("Copy() read %d bytes, want %d", n, 1<<20)
		}
	})

	t.Run("identity is not limited", func(t *testing.T) {
		c := NewCompressors(WithMaxDecompressedSize(1))

		reader, err := c.Decompress(io.NopCloser(strings.NewReader(testData)), "identity")
		if err != nil {
			t.Fatalf("Decompress() error: %v", err)
		}

		got, err := io.ReadAll(reader)
		if err != nil || string(got) != testData {
			t.Fatalf("ReadAll() = %d bytes, %v; want %d bytes", len(got), err, len(testData))
		}
	})
}

func TestZstdRejectsLargeWindow(t *testing.T) {
	var compressed bytes.Buffer

	// Only multi-block frames declare their window size; a small input would be
	// written as a single-segment frame, which has no window descriptor.
	data := make([]byte, 1<<20)
	_, _ = rand.Read(data)

	zw, err := zstd.NewWriter(&compressed, zstd.WithWindowSize(2*zstdMaxWindowSize))
	if err != nil {
		t.Fatalf("zstd.NewWriter() error: %v", err)
	}

	if _, err := io.Copy(zw, bytes.NewReader(data)); err != nil {
		t.Fatalf("Copy() error: %v", err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}

	reader, err := ZstdCompressor{}.NewReader(&compressed)
	if err == nil {
		defer reader.Close()

		_, err = io.ReadAll(reader)
	}

	if err == nil || !strings.Contains(err.Error(), "window size exceeded") {
		t.Fatalf("expected a window size error for a 16 MiB window, got: %v", err)
	}
}

// bufferBody is a ReadCloser that exposes Bytes and Len, like *bytes.Buffer.
type bufferBody struct {
	*bytes.Buffer
}

func (bufferBody) Close() error { return nil }

func TestZstdBufferInputIsStreamed(t *testing.T) {
	var bomb bytes.Buffer
	if _, err := Default.CompressFormat(&bomb, bytes.NewReader(make([]byte, 64<<20)), EncodingZstd); err != nil {
		t.Fatalf("CompressFormat() error: %v", err)
	}

	c := NewCompressors(WithMaxDecompressedSize(1 << 20))

	var before, after runtime.MemStats

	runtime.GC()
	runtime.ReadMemStats(&before)

	reader, err := c.DecompressFormat(bufferBody{bytes.NewBuffer(bomb.Bytes())}, EncodingZstd)
	if err != nil {
		t.Fatalf("DecompressFormat() error: %v", err)
	}
	defer reader.Close()

	n, err := io.Copy(io.Discard, reader)

	runtime.ReadMemStats(&after)

	if !errors.Is(err, ErrDecompressedSizeExceeded) || n != 1<<20 {
		t.Fatalf("Copy() = %d, %v; want %d, %v", n, err, 1<<20, ErrDecompressedSizeExceeded)
	}

	// Decoding the whole 64 MiB in memory up front would allocate far more than this.
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 32<<20 {
		t.Errorf("decompressing allocated %d MiB; the input was not streamed", allocated>>20)
	}
}
