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
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/gzip"
)

func TestNegotiate(t *testing.T) {
	c := NewCompressors()

	tests := []struct {
		accept string
		want   CompressionFormat
		wantOK bool
	}{
		{"", EncodingIdentity, true},
		{"   ", EncodingIdentity, true},
		{"gzip", EncodingGzip, true},
		{"GZIP", EncodingGzip, true},
		{"x-gzip", EncodingGzip, true},
		{"gzip, deflate, br", EncodingGzip, true},
		// The header order carries no meaning; the server preference breaks ties.
		{"deflate, gzip", EncodingGzip, true},
		{"deflate, gzip, zstd", EncodingZstd, true},
		{"gzip;q=0.5, deflate", EncodingDeflate, true},
		{"gzip;Q=0.2, deflate;q=0.1", EncodingGzip, true},
		{"gzip ; q=0.2 , deflate ; q=0.3", EncodingDeflate, true},
		{"*", EncodingZstd, true},
		{"*;q=0.5, gzip;q=0.8", EncodingGzip, true},
		{"gzip;q=0, *", EncodingZstd, true},
		{"zstd;q=0, gzip;q=0, *;q=0.1", EncodingDeflate, true},
		// Items with an invalid q-value are ignored.
		{"gzip;q=abc, deflate;q=0.1", EncodingDeflate, true},
		{"gzip;q=2", EncodingIdentity, true},
		{"gzip;q=-1, deflate;q=0.1", EncodingDeflate, true},
		{"gzip;q=0.000, deflate;q=0.5", EncodingDeflate, true},
		// Values outside the RFC 9110 q-value grammar are invalid, so their items are ignored.
		{"gzip;q=, deflate;q=0.5", EncodingDeflate, true},
		{"gzip;q, deflate;q=0.5", EncodingDeflate, true},
		{"gzip;q=NaN, deflate;q=0.5", EncodingDeflate, true},
		{"gzip;q=0x1p-1, deflate;q=0.4", EncodingDeflate, true},
		{"gzip;q=5e-1, deflate;q=0.4", EncodingDeflate, true},
		{"gzip;q=+0.5, deflate;q=0.4", EncodingDeflate, true},
		{"gzip;q=.5, deflate;q=0.4", EncodingDeflate, true},
		{"gzip;q=1.001, deflate;q=0.5", EncodingDeflate, true},
		{"gzip;q=0.0001, deflate;q=0.00005", EncodingIdentity, true},
		{"identity;q=NaN", EncodingIdentity, true},
		{"gzip;q=1.000, deflate;q=0.999", EncodingGzip, true},
		{"gzip;q=0., deflate;q=0.5", EncodingDeflate, true},
		// Other parameters are ignored.
		{"gzip;level=9, deflate;q=0.5", EncodingGzip, true},
		// Nothing registered is acceptable, but identity still is.
		{"br", EncodingIdentity, true},
		{"gzip;q=0", EncodingIdentity, true},
		{"identity", EncodingIdentity, true},
		// Compression wins a tie with identity; a higher identity q-value wins.
		{"gzip, identity", EncodingGzip, true},
		{"gzip;q=0.5, identity", EncodingIdentity, true},
		// Nothing is acceptable.
		{"identity;q=0", "", false},
		{"identity;q=0, br", "", false},
		{"*;q=0", "", false},
		{"*;q=0, identity", EncodingIdentity, true},
		{"*;q=0, gzip", EncodingGzip, true},
	}

	for _, tt := range tests {
		t.Run(tt.accept, func(t *testing.T) {
			got, ok := c.Negotiate(tt.accept)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("Negotiate(%q) = %q, %t; want %q, %t", tt.accept, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestNegotiateFollowsPreferredOrder(t *testing.T) {
	c := NewCompressors(WithPreferredOrder(EncodingDeflate, EncodingGzip))

	if got, _ := c.Negotiate("*"); got != EncodingDeflate {
		t.Errorf("Negotiate(*) = %q, want %q", got, EncodingDeflate)
	}

	if got, _ := c.Negotiate("zstd, gzip"); got != EncodingGzip {
		t.Errorf("Negotiate(zstd, gzip) = %q, want %q", got, EncodingGzip)
	}
}

func TestParseContentEncoding(t *testing.T) {
	c := NewCompressors()

	tests := []struct {
		value   string
		want    []CompressionFormat
		wantErr error
	}{
		{"", nil, nil},
		{"identity", nil, nil},
		{"gzip", []CompressionFormat{EncodingGzip}, nil},
		// Order is kept: the first encoding was applied first.
		{"deflate, gzip", []CompressionFormat{EncodingDeflate, EncodingGzip}, nil},
		{"zstd, deflate, gzip", []CompressionFormat{EncodingZstd, EncodingDeflate, EncodingGzip}, nil},
		{" GZIP ,, identity, zstd ", []CompressionFormat{EncodingGzip, EncodingZstd}, nil},
		{"x-gzip", []CompressionFormat{EncodingGzip}, nil},
		{"*", nil, ErrUnsupportedCompressionFormat},
		{"gzip;q=1", nil, ErrUnsupportedCompressionFormat},
		{"br", nil, ErrUnsupportedCompressionFormat},
		{"gzip, br", nil, ErrUnsupportedCompressionFormat},
		{strings.Repeat("gzip, ", DefaultMaxEncodingLayers), []CompressionFormat{
			EncodingGzip, EncodingGzip, EncodingGzip, EncodingGzip, EncodingGzip,
		}, nil},
		{strings.Repeat("gzip, ", DefaultMaxEncodingLayers+1), nil, ErrTooManyEncodingLayers},
	}

	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			got, err := c.ParseContentEncoding(tt.value)

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ParseContentEncoding(%q) error = %v, want %v", tt.value, err, tt.wantErr)
			}

			if !slices.Equal(got, tt.want) {
				t.Errorf("ParseContentEncoding(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

// xorCompressor is a toy format for testing custom registration.
type xorCompressor struct{}

type xorStream struct {
	w io.Writer
	r io.Reader
}

func (x xorStream) Write(p []byte) (int, error) {
	out := make([]byte, len(p))
	for i, b := range p {
		out[i] = b ^ 0x5a
	}

	return x.w.Write(out)
}

func (x xorStream) Read(p []byte) (int, error) {
	n, err := x.r.Read(p)
	for i := range n {
		p[i] ^= 0x5a
	}

	return n, err
}

func (xorStream) Close() error { return nil }

func (xorCompressor) NewWriter(w io.Writer) (io.WriteCloser, error) {
	return xorStream{w: w}, nil
}

func (xorCompressor) NewReader(r io.Reader) (io.ReadCloser, error) {
	return xorStream{r: r}, nil
}

func TestWithCompressor(t *testing.T) {
	c := NewCompressors(WithCompressor("X-Xor", xorCompressor{}))

	if !c.Supports("x-xor") {
		t.Fatal("Supports(x-xor) = false")
	}

	if got := c.AcceptEncoding(); got != "zstd, gzip, deflate, x-xor" {
		t.Errorf("AcceptEncoding() = %q", got)
	}

	if got, _ := c.Negotiate("x-xor, gzip;q=0.5"); got != "x-xor" {
		t.Errorf("Negotiate() = %q, want x-xor", got)
	}

	testData := "custom format roundtrip"

	var compressed bytes.Buffer
	if _, err := c.Compress(&compressed, strings.NewReader(testData), "x-xor, gzip"); err != nil {
		t.Fatalf("Compress() error: %v", err)
	}

	reader, err := c.Decompress(io.NopCloser(&compressed), "X-XOR, gzip")
	if err != nil {
		t.Fatalf("Decompress() error: %v", err)
	}
	defer reader.Close()

	got, err := io.ReadAll(reader)
	if err != nil || string(got) != testData {
		t.Fatalf("roundtrip = %q, %v; want %q", got, err, testData)
	}

	// The default instance is not affected.
	if NewCompressors().Supports("x-xor") {
		t.Error("registration leaked into another instance")
	}
}

func TestWithCompressorPanics(t *testing.T) {
	for _, tt := range []struct {
		format     CompressionFormat
		compressor Compressor
	}{
		{"", xorCompressor{}},
		{"identity", xorCompressor{}},
		{"*", xorCompressor{}},
		{"xor", nil},
		// Not HTTP tokens.
		{"br;q=1", xorCompressor{}},
		{"foo,bar", xorCompressor{}},
		{"a b", xorCompressor{}},
		{"x\"y", xorCompressor{}},
		{"x(y)", xorCompressor{}},
		{"x/y", xorCompressor{}},
		{"x@y", xorCompressor{}},
		{"x=y", xorCompressor{}},
		{"x\x00y", xorCompressor{}},
		{"x\ny", xorCompressor{}},
		{"ü", xorCompressor{}},
		{"x-\u212Az", xorCompressor{}},
	} {
		t.Run(string(tt.format), func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("WithCompressor(%q) did not panic", tt.format)
				}
			}()

			WithCompressor(tt.format, tt.compressor)
		})
	}
}

func TestPreferredOrderAndFormats(t *testing.T) {
	c := NewCompressors(WithPreferredOrder("GZIP", "br", EncodingGzip))

	want := []CompressionFormat{EncodingGzip, EncodingZstd, EncodingDeflate}
	if got := c.Formats(); !slices.Equal(got, want) {
		t.Errorf("Formats() = %v, want %v", got, want)
	}

	if got := c.AcceptEncoding(); got != "gzip, zstd, deflate" {
		t.Errorf("AcceptEncoding() = %q", got)
	}

	formats := c.Formats()
	formats[0] = "mutated"

	if c.Formats()[0] != EncodingGzip {
		t.Error("Formats() shares its slice")
	}
}

func TestCompressionLevels(t *testing.T) {
	payload := strings.Repeat("compression level test, ", 4000)

	sizeWith := func(t *testing.T, compressor Compressor) int {
		t.Helper()

		var buf bytes.Buffer
		if _, err := compressWith(compressor, &buf, strings.NewReader(payload)); err != nil {
			t.Fatalf("compress error: %v", err)
		}

		reader, err := compressor.NewReader(bytes.NewReader(buf.Bytes()))
		if err != nil {
			t.Fatalf("NewReader() error: %v", err)
		}
		defer reader.Close()

		got, err := io.ReadAll(reader)
		if err != nil || string(got) != payload {
			t.Fatalf("roundtrip failed: %d bytes, %v", len(got), err)
		}

		return buf.Len()
	}

	t.Run("gzip", func(t *testing.T) {
		stored, err := NewGzipCompressor(gzip.NoCompression)
		if err != nil {
			t.Fatal(err)
		}

		best, err := NewGzipCompressor(gzip.BestCompression)
		if err != nil {
			t.Fatal(err)
		}

		if sizeWith(t, stored) <= sizeWith(t, best) {
			t.Error("NoCompression output is not larger than BestCompression output")
		}

		if _, err := NewGzipCompressor(10); !errors.Is(err, ErrInvalidCompressionLevel) {
			t.Errorf("NewGzipCompressor(10) error = %v, want %v", err, ErrInvalidCompressionLevel)
		}
	})

	t.Run("deflate", func(t *testing.T) {
		stored, err := NewDeflateCompressor(0)
		if err != nil {
			t.Fatal(err)
		}

		best, err := NewDeflateCompressor(9)
		if err != nil {
			t.Fatal(err)
		}

		if sizeWith(t, stored) <= sizeWith(t, best) {
			t.Error("level 0 output is not larger than level 9 output")
		}

		if _, err := NewDeflateCompressor(42); !errors.Is(err, ErrInvalidCompressionLevel) {
			t.Errorf("NewDeflateCompressor(42) error = %v, want %v", err, ErrInvalidCompressionLevel)
		}
	})

	t.Run("zstd", func(t *testing.T) {
		for _, level := range []int{1, 3, 9, 22} {
			compressor, err := NewZstdCompressor(level)
			if err != nil {
				t.Fatalf("NewZstdCompressor(%d) error: %v", level, err)
			}

			sizeWith(t, compressor)
		}

		for _, level := range []int{0, 23, -1} {
			if _, err := NewZstdCompressor(level); !errors.Is(err, ErrInvalidCompressionLevel) {
				t.Errorf("NewZstdCompressor(%d) error = %v, want %v", level, err, ErrInvalidCompressionLevel)
			}
		}
	})

	t.Run("registered level is used", func(t *testing.T) {
		stored, err := NewGzipCompressor(gzip.NoCompression)
		if err != nil {
			t.Fatal(err)
		}

		c := NewCompressors(WithCompressor(EncodingGzip, stored))

		var buf bytes.Buffer
		if _, err := c.CompressFormat(&buf, strings.NewReader(payload), EncodingGzip); err != nil {
			t.Fatal(err)
		}

		if buf.Len() < len(payload) {
			t.Errorf("output %d bytes is smaller than input %d: level was not applied", buf.Len(), len(payload))
		}
	})
}

func TestCompressorsNewWriter(t *testing.T) {
	c := NewCompressors()
	formats := []CompressionFormat{EncodingDeflate, EncodingGzip, EncodingZstd}

	var buf bytes.Buffer

	writer, err := c.NewWriter(&buf, formats...)
	if err != nil {
		t.Fatalf("NewWriter() error: %v", err)
	}

	if _, err := io.WriteString(writer, "first;"); err != nil {
		t.Fatal(err)
	}

	flusher, ok := writer.(interface{ Flush() error })
	if !ok {
		t.Fatal("chained writer does not implement Flush")
	}

	if err := flusher.Flush(); err != nil {
		t.Fatalf("Flush() error: %v", err)
	}

	// After a flush, what was written so far can be decoded without closing.
	reader, err := c.DecompressFormat(io.NopCloser(bytes.NewReader(slices.Clone(buf.Bytes()))), formats...)
	if err != nil {
		t.Fatalf("DecompressFormat() error: %v", err)
	}

	partial := make([]byte, len("first;"))
	if _, err := io.ReadFull(reader, partial); err != nil || string(partial) != "first;" {
		t.Fatalf("flushed data = %q, %v; want %q", partial, err, "first;")
	}

	_ = reader.Close()

	if _, err := io.WriteString(writer, "second"); err != nil {
		t.Fatal(err)
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}

	reader, err = c.DecompressFormat(io.NopCloser(&buf), formats...)
	if err != nil {
		t.Fatalf("DecompressFormat() error: %v", err)
	}
	defer reader.Close()

	got, err := io.ReadAll(reader)
	if err != nil || string(got) != "first;second" {
		t.Fatalf("ReadAll() = %q, %v; want %q", got, err, "first;second")
	}

	t.Run("no formats passes through", func(t *testing.T) {
		var out bytes.Buffer

		writer, err := c.NewWriter(&out)
		if err != nil {
			t.Fatal(err)
		}

		_, _ = io.WriteString(writer, "plain")
		_ = writer.Close()

		if out.String() != "plain" {
			t.Errorf("output = %q, want %q", out.String(), "plain")
		}
	})

	t.Run("unsupported format", func(t *testing.T) {
		_, err := c.NewWriter(io.Discard, EncodingGzip, "br")
		if !errors.Is(err, ErrUnsupportedCompressionFormat) {
			t.Errorf("NewWriter() error = %v, want %v", err, ErrUnsupportedCompressionFormat)
		}
	})
}

func TestIdentityIsNoOp(t *testing.T) {
	c := NewCompressors(WithMaxEncodingLayers(1))
	testData := "identity passes through"

	t.Run("NewWriter", func(t *testing.T) {
		var buf bytes.Buffer

		writer, err := c.NewWriter(&buf, EncodingIdentity)
		if err != nil {
			t.Fatalf("NewWriter(identity) error: %v", err)
		}

		_, _ = io.WriteString(writer, testData)

		if err := writer.Close(); err != nil {
			t.Fatalf("Close() error: %v", err)
		}

		if buf.String() != testData {
			t.Errorf("output = %q, want %q", buf.String(), testData)
		}
	})

	t.Run("CompressFormat", func(t *testing.T) {
		var buf bytes.Buffer

		n, err := c.CompressFormat(&buf, strings.NewReader(testData), EncodingIdentity, "")
		if err != nil || n != int64(len(testData)) || buf.String() != testData {
			t.Errorf("CompressFormat(identity) = %d, %v, %q", n, err, buf.String())
		}
	})

	t.Run("DecompressFormat", func(t *testing.T) {
		original := io.NopCloser(strings.NewReader(testData))

		reader, err := c.DecompressFormat(original, EncodingIdentity)
		if err != nil {
			t.Fatalf("DecompressFormat(identity) error: %v", err)
		}

		if reader != original {
			t.Error("DecompressFormat(identity) did not return the reader as is")
		}
	})

	t.Run("identity does not count as a layer", func(t *testing.T) {
		formats := []CompressionFormat{EncodingIdentity, EncodingGzip, EncodingIdentity}

		var buf bytes.Buffer
		if _, err := c.CompressFormat(&buf, strings.NewReader(testData), formats...); err != nil {
			t.Fatalf("CompressFormat(%v) error: %v", formats, err)
		}

		reader, err := c.DecompressFormat(io.NopCloser(&buf), formats...)
		if err != nil {
			t.Fatalf("DecompressFormat(%v) error: %v", formats, err)
		}
		defer reader.Close()

		got, err := io.ReadAll(reader)
		if err != nil || string(got) != testData {
			t.Errorf("roundtrip = %q, %v", got, err)
		}
	})
}

// TestNegotiateThenNewWriter runs the handler documented in the README.
func TestNegotiateThenNewWriter(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		format, ok := Default.Negotiate(r.Header.Get("Accept-Encoding"))
		if !ok {
			http.Error(w, "no acceptable encoding", http.StatusNotAcceptable)

			return
		}

		if format != EncodingIdentity {
			w.Header().Set("Content-Encoding", string(format))
		}

		writer, err := Default.NewWriter(w, format)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)

			return
		}
		defer writer.Close()

		_, _ = io.WriteString(writer, "hello")
	}

	tests := []struct {
		accept       string
		wantStatus   int
		wantEncoding string
	}{
		{"", http.StatusOK, ""},
		{"br", http.StatusOK, ""},
		{"identity", http.StatusOK, ""},
		{"gzip", http.StatusOK, "gzip"},
		{"identity;q=0", http.StatusNotAcceptable, ""},
	}

	for _, tt := range tests {
		t.Run(tt.accept, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.accept != "" {
				request.Header.Set("Accept-Encoding", tt.accept)
			}

			recorder := httptest.NewRecorder()
			handler(recorder, request)

			response := recorder.Result()
			defer response.Body.Close()

			if response.StatusCode != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", response.StatusCode, tt.wantStatus, recorder.Body.String())
			}

			encoding := response.Header.Get("Content-Encoding")
			if encoding != tt.wantEncoding {
				t.Errorf("Content-Encoding = %q, want %q", encoding, tt.wantEncoding)
			}

			if tt.wantStatus != http.StatusOK {
				return
			}

			body, err := Default.Decompress(response.Body, encoding)
			if err != nil {
				t.Fatalf("Decompress() error: %v", err)
			}
			defer body.Close()

			got, err := io.ReadAll(body)
			if err != nil || string(got) != "hello" {
				t.Errorf("body = %q, %v; want %q", got, err, "hello")
			}
		})
	}
}

func TestParseQValue(t *testing.T) {
	valid := map[string]float32{
		"0": 0, "0.": 0, "0.5": 0.5, "0.05": 0.05, "0.123": 0.123, "0.999": 0.999,
		"1": 1, "1.": 1, "1.0": 1, "1.000": 1,
	}

	for value, want := range valid {
		got, err := parseQValue(value)
		if err != nil || got != want {
			t.Errorf("parseQValue(%q) = %v, %v; want %v", value, got, err, want)
		}
	}

	for _, value := range []string{
		"", " ", "2", "1.5", "1.001", "1.0000", "0.1234", "-0", "+1", ".5", "0,5",
		"00", "01", "0..5", "0.5.", "0x1", "1e0", "5e-1", "NaN", "Inf", "infinity", "0.5 ",
	} {
		if got, err := parseQValue(value); !errors.Is(err, ErrInvalidQualityValue) {
			t.Errorf("parseQValue(%q) = %v, %v; want %v", value, got, err, ErrInvalidQualityValue)
		}
	}
}

func TestWithCompressorAcceptsTokens(t *testing.T) {
	// Every tchar from RFC 9110 section 5.6.2, plus case and surrounding spaces.
	name := CompressionFormat(" \tX-Codec_v1.2+!#$%&'^`|~ ")
	c := NewCompressors(WithCompressor(name, xorCompressor{}))

	const want = "x-codec_v1.2+!#$%&'^`|~"
	if !c.Supports(want) {
		t.Fatalf("Supports(%q) = false; registered formats: %v", want, c.Formats())
	}

	if got, _ := c.Negotiate(want); got != want {
		t.Errorf("Negotiate(%q) = %q", want, got)
	}

	if formats, err := c.ParseContentEncoding(want + ", gzip"); err != nil || len(formats) != 2 {
		t.Errorf("ParseContentEncoding() = %v, %v", formats, err)
	}
}

func TestFormatNamesAreASCII(t *testing.T) {
	c := NewCompressors(WithCompressor("x-kz", xorCompressor{}))

	// The Kelvin sign lower-cases to an ASCII "k" with Unicode case mapping.
	if formats, err := c.ParseContentEncoding("X-\u212AZ"); err == nil {
		t.Errorf("ParseContentEncoding(Kelvin sign) = %v; want an error", formats)
	}

	if got, _ := c.Negotiate("x-\u212Az"); got != EncodingIdentity {
		t.Errorf("Negotiate(Kelvin sign) = %q, want identity", got)
	}

	// Only spaces and tabs surround header values; other Unicode spaces are not trimmed.
	if _, err := c.ParseContentEncoding("\u00a0gzip"); err == nil {
		t.Error("ParseContentEncoding(no-break space) succeeded; want an error")
	}

	if formats, err := c.ParseContentEncoding("\tX-KZ "); err != nil || len(formats) != 1 || formats[0] != "x-kz" {
		t.Errorf("ParseContentEncoding(tab and upper case) = %v, %v", formats, err)
	}
}

func TestASCIILower(t *testing.T) {
	for in, want := range map[string]string{
		"":          "",
		"gzip":      "gzip",
		"GZip":      "gzip",
		"X-GZIP":    "x-gzip",
		"\u212A":    "\u212A",
		"ÄB\u0130c": "Äb\u0130c",
	} {
		if got := asciiLower(in); got != want {
			t.Errorf("asciiLower(%q) = %q, want %q", in, got, want)
		}
	}

	if allocs := testing.AllocsPerRun(100, func() { _ = asciiLower("gzip") }); allocs != 0 {
		t.Errorf("asciiLower allocated %v times for a lower-case name", allocs)
	}
}
