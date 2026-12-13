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
	"io"
	"slices"
	"strings"
	"testing"
)

var errWrite = errors.New("write failed")

// failingWriter accepts the first `remaining` writes, then fails.
type failingWriter struct {
	remaining int
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.remaining <= 0 {
		return 0, errWrite
	}

	f.remaining--

	return len(p), nil
}

// trackingCloser records whether Close was called.
type trackingCloser struct {
	io.Reader

	closed bool
}

func (tc *trackingCloser) Close() error {
	tc.closed = true

	return nil
}

func TestCompressReportsCloseError(t *testing.T) {
	c := NewCompressors()

	// Small inputs are buffered by the encoder and only written on Close.
	for _, format := range []CompressionFormat{EncodingGzip, EncodingDeflate, EncodingZstd} {
		t.Run(string(format), func(t *testing.T) {
			_, err := c.CompressFormat(&failingWriter{}, strings.NewReader("x"), format)
			if !errors.Is(err, errWrite) {
				t.Fatalf("CompressFormat(%s) error = %v, want %v", format, err, errWrite)
			}
		})
	}
}

func TestCompressFormatReturnsInputSize(t *testing.T) {
	c := NewCompressors()
	testData := strings.Repeat("hello world ", 10000)

	tests := [][]CompressionFormat{
		{EncodingGzip},
		{EncodingGzip, EncodingZstd},
		{EncodingGzip, EncodingZstd, EncodingDeflate},
		{EncodingDeflate, EncodingGzip, EncodingZstd, EncodingGzip},
	}

	for _, formats := range tests {
		var buf bytes.Buffer

		n, err := c.CompressFormat(&buf, strings.NewReader(testData), formats...)
		if err != nil {
			t.Fatalf("CompressFormat(%v) error: %v", formats, err)
		}

		if n != int64(len(testData)) {
			t.Errorf("CompressFormat(%v) n = %d, want %d", formats, n, len(testData))
		}
	}
}

func TestCompressMultipleFormatsWriteError(t *testing.T) {
	c := NewCompressors()
	formats := []CompressionFormat{EncodingGzip, EncodingZstd, EncodingDeflate}

	_, err := c.CompressFormat(&failingWriter{}, strings.NewReader("hello"), formats...)
	if !errors.Is(err, errWrite) {
		t.Fatalf("CompressFormat() error = %v, want %v", err, errWrite)
	}
}

func TestParseSupportedEncodingQualityEdgeCases(t *testing.T) {
	c := NewCompressors()

	tests := []struct {
		name     string
		encoding string
		want     []CompressionFormat
		wantErr  error
	}{
		{
			"q=0 is not acceptable",
			"gzip;q=0, zstd",
			[]CompressionFormat{EncodingZstd},
			nil,
		},
		{
			"q=0.000 is not acceptable",
			"gzip;q=0.000, deflate;q=0.5",
			[]CompressionFormat{EncodingDeflate},
			nil,
		},
		{
			"invalid q keeps format with lowest priority",
			"gzip;q=abc, zstd;q=0.1",
			[]CompressionFormat{EncodingZstd, EncodingGzip},
			nil,
		},
		{
			"q above 1 is invalid",
			"gzip;q=2, zstd;q=0.1",
			[]CompressionFormat{EncodingZstd, EncodingGzip},
			ErrInvalidQualityValue,
		},
		{
			"negative q is invalid",
			"gzip;q=-1, zstd;q=0.1",
			[]CompressionFormat{EncodingZstd, EncodingGzip},
			ErrInvalidQualityValue,
		},
		{
			"wildcard follows preference order",
			"*",
			[]CompressionFormat{EncodingZstd, EncodingGzip, EncodingDeflate},
			nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := c.ParseSupportedEncoding(tt.encoding)

			if !slices.Equal(got, tt.want) {
				t.Errorf("ParseSupportedEncoding(%q) = %v, want %v", tt.encoding, got, tt.want)
			}

			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("ParseSupportedEncoding(%q) error = %v, want %v", tt.encoding, err, tt.wantErr)
			}

			if err != nil && strings.Contains(err.Error(), "%!") {
				t.Errorf("ParseSupportedEncoding(%q) malformed error: %v", tt.encoding, err)
			}
		})
	}
}

func TestParseSupportedEncodingWildcardIsACopy(t *testing.T) {
	c := NewCompressors()

	got, _ := c.ParseSupportedEncoding("*")
	got[0] = "mutated"

	again, _ := c.ParseSupportedEncoding("*")
	if again[0] != EncodingZstd {
		t.Fatalf("wildcard result shares state: got %v", again)
	}
}

func TestWildcardIsNotAContentEncoding(t *testing.T) {
	c := NewCompressors()

	_, err := c.Compress(&bytes.Buffer{}, strings.NewReader("x"), "*")
	if !errors.Is(err, ErrUnsupportedCompressionFormat) {
		t.Errorf("Compress(*) error = %v, want %v", err, ErrUnsupportedCompressionFormat)
	}

	_, err = c.Decompress(io.NopCloser(strings.NewReader("x")), " * ")
	if !errors.Is(err, ErrUnsupportedCompressionFormat) {
		t.Errorf("Decompress(*) error = %v, want %v", err, ErrUnsupportedCompressionFormat)
	}
}

func TestDecompressFormatClosesReaderOnError(t *testing.T) {
	c := NewCompressors()

	var compressed bytes.Buffer

	_, err := c.CompressFormat(&compressed, strings.NewReader("hello"), EncodingZstd)
	if err != nil {
		t.Fatalf("CompressFormat() error: %v", err)
	}

	t.Run("unsupported format", func(t *testing.T) {
		reader := &trackingCloser{Reader: bytes.NewReader(compressed.Bytes())}

		_, err := c.DecompressFormat(reader, "brotli", EncodingZstd)
		if !errors.Is(err, ErrUnsupportedCompressionFormat) {
			t.Fatalf("DecompressFormat() error = %v, want %v", err, ErrUnsupportedCompressionFormat)
		}

		if !reader.closed {
			t.Error("DecompressFormat() did not close the reader on error")
		}
	})

	t.Run("invalid gzip header", func(t *testing.T) {
		reader := &trackingCloser{Reader: strings.NewReader("not gzip")}

		_, err := c.DecompressFormat(reader, EncodingGzip)
		if err == nil {
			t.Fatal("DecompressFormat() expected error, got nil")
		}

		if !reader.closed {
			t.Error("DecompressFormat() did not close the reader on error")
		}
	})
}
