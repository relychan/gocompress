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
	"strconv"
	"strings"
	"testing"
)

// encodingFormats are the formats that change data.
var encodingFormats = []CompressionFormat{EncodingGzip, EncodingDeflate, EncodingZstd}

// fuzzFormats maps fuzzer bytes to formats; identity and empty entries exercise skipping.
var fuzzFormats = append(slices.Clone(encodingFormats), EncodingIdentity, "")

// pickFormats turns each selector byte into a format, up to the default layer limit.
func pickFormats(selectors []byte) []CompressionFormat {
	formats := make([]CompressionFormat, 0, len(selectors))

	for _, selector := range selectors {
		if len(formats) == DefaultMaxEncodingLayers {
			break
		}

		formats = append(formats, fuzzFormats[int(selector)%len(fuzzFormats)])
	}

	return formats
}

// asciiUpper upper-cases ASCII letters only, as HTTP tokens are case-insensitive ASCII.
func asciiUpper(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 'a' + 'A'
		}

		return r
	}, s)
}

func FuzzNegotiate(f *testing.F) {
	for _, seed := range []string{
		"", "gzip", "x-gzip", "deflate, gzip", "gzip;q=0.5, deflate", "*", "*;q=0",
		"identity;q=0", "gzip;q=0, *", "gzip;q=abc", "gzip;q=2", "gzip ; Q=0.2 , zstd;q=1.0",
		"br;q=1, zstd;q=0.999", ",,;;=,", "gzip;q=", "gzip;q=1;q=0", "*;q=0, identity",
	} {
		f.Add(seed)
	}

	c := NewCompressors()

	f.Fuzz(func(t *testing.T, accept string) {
		format, ok := c.Negotiate(accept)

		if !ok {
			if format != "" {
				t.Fatalf("Negotiate(%q) = %q, false; want an empty format", accept, format)
			}

			return
		}

		if format != EncodingIdentity && !c.Supports(format) {
			t.Fatalf("Negotiate(%q) = %q, which is not registered", accept, format)
		}

		// Header tokens are case-insensitive.
		upper, upperOK := c.Negotiate(asciiUpper(accept))
		if upper != format || upperOK != ok {
			t.Fatalf("Negotiate(%q) = %q, %t but the upper-case value gives %q, %t",
				accept, format, ok, upper, upperOK)
		}
	})
}

func FuzzParseContentEncoding(f *testing.F) {
	for _, seed := range []string{
		"", "gzip", "deflate, gzip", " GZIP ,, identity, zstd ", "x-gzip", "*", "gzip;q=1",
		"br", strings.Repeat("gzip,", 6), "identity, identity", ",,,",
	} {
		f.Add(seed)
	}

	c := NewCompressors()

	f.Fuzz(func(t *testing.T, value string) {
		formats, err := c.ParseContentEncoding(value)
		if err != nil {
			if !errors.Is(err, ErrUnsupportedCompressionFormat) && !errors.Is(err, ErrTooManyEncodingLayers) {
				t.Fatalf("ParseContentEncoding(%q) returned an unexpected error: %v", value, err)
			}

			if formats != nil {
				t.Fatalf("ParseContentEncoding(%q) returned formats with an error", value)
			}

			return
		}

		if len(formats) > DefaultMaxEncodingLayers {
			t.Fatalf("ParseContentEncoding(%q) returned %d layers", value, len(formats))
		}

		names := make([]string, len(formats))

		for i, format := range formats {
			if !c.Supports(format) {
				t.Fatalf("ParseContentEncoding(%q) returned unregistered %q", value, format)
			}

			names[i] = string(format)
		}

		// Writing the result back as a header gives the same formats.
		again, err := c.ParseContentEncoding(strings.Join(names, ", "))
		if err != nil || len(again) != len(formats) {
			t.Fatalf("re-parsing %v gave %v, %v", formats, again, err)
		}

		for i := range formats {
			if again[i] != formats[i] {
				t.Fatalf("re-parsing %v gave %v", formats, again)
			}
		}
	})
}

func FuzzRoundtrip(f *testing.F) {
	f.Add([]byte("hello world"), []byte{0})
	f.Add([]byte(""), []byte{2})
	f.Add(bytes.Repeat([]byte("abc"), 5000), []byte{0, 1, 2})
	f.Add([]byte{0, 0xff, 0x1f, 0x8b, 0x28, 0xb5, 0x2f, 0xfd}, []byte{2, 3, 0, 1, 2})

	c := NewCompressors()

	f.Fuzz(func(t *testing.T, data, selectors []byte) {
		formats := pickFormats(selectors)

		var compressed bytes.Buffer

		n, err := c.CompressFormat(&compressed, bytes.NewReader(data), formats...)
		if err != nil {
			t.Fatalf("CompressFormat(%v) error: %v", formats, err)
		}

		if n != int64(len(data)) {
			t.Fatalf("CompressFormat(%v) read %d bytes, want %d", formats, n, len(data))
		}

		reader, err := c.DecompressFormat(io.NopCloser(&compressed), formats...)
		if err != nil {
			t.Fatalf("DecompressFormat(%v) error: %v", formats, err)
		}

		got, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("ReadAll(%v) error: %v", formats, err)
		}

		if err := reader.Close(); err != nil {
			t.Fatalf("Close() error: %v", err)
		}

		if !bytes.Equal(got, data) {
			t.Fatalf("roundtrip with %v changed the data: got %d bytes, want %d", formats, len(got), len(data))
		}
	})
}

func FuzzDecompress(f *testing.F) {
	// Valid streams, so mutations explore near-valid input.
	for i, format := range []CompressionFormat{EncodingGzip, EncodingDeflate, EncodingZstd} {
		var buf bytes.Buffer
		if _, err := Default.CompressFormat(&buf, strings.NewReader(strings.Repeat("fuzz ", 200)), format); err != nil {
			f.Fatal(err)
		}

		f.Add(buf.Bytes(), byte(i))
	}

	f.Add([]byte{}, byte(0))
	f.Add([]byte{0x1f, 0x8b, 0x08, 0x00}, byte(0))
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00}, byte(2))

	const limit = 1 << 20

	c := NewCompressors(WithMaxDecompressedSize(limit))
	known := strings.Repeat("known good ", 100)
	knownStreams := map[CompressionFormat][]byte{}

	for _, format := range []CompressionFormat{EncodingGzip, EncodingDeflate, EncodingZstd} {
		var buf bytes.Buffer
		if _, err := c.CompressFormat(&buf, strings.NewReader(known), format); err != nil {
			f.Fatal(err)
		}

		knownStreams[format] = buf.Bytes()
	}

	f.Fuzz(func(t *testing.T, data []byte, selector byte) {
		format := encodingFormats[int(selector)%len(encodingFormats)]

		reader, err := c.DecompressFormat(io.NopCloser(bytes.NewReader(data)), format)
		if err == nil {
			n, _ := io.Copy(io.Discard, reader)
			if n > limit {
				t.Fatalf("read %d bytes past the %d byte limit", n, limit)
			}

			if err := reader.Close(); err != nil {
				t.Fatalf("Close() error: %v", err)
			}

			if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, ErrClosed) {
				t.Fatalf("Read() after Close error = %v, want %v", err, ErrClosed)
			}
		}

		// Whatever state the garbage left behind, a pooled decoder must decode valid input.
		reader, err = c.DecompressFormat(io.NopCloser(bytes.NewReader(knownStreams[format])), format)
		if err != nil {
			t.Fatalf("decoding a valid %s stream after fuzz input failed: %v", format, err)
		}
		defer reader.Close()

		got, err := io.ReadAll(reader)
		if err != nil || string(got) != known {
			t.Fatalf("decoding a valid %s stream after fuzz input gave %d bytes, %v", format, len(got), err)
		}
	})
}

func FuzzStreamingWriter(f *testing.F) {
	f.Add([]byte("hello streaming world"), []byte{0, 2}, []byte{5, 0, 3})
	f.Add(bytes.Repeat([]byte("z"), 70000), []byte{2}, []byte{255, 1})

	c := NewCompressors()

	f.Fuzz(func(t *testing.T, data, selectors, chunks []byte) {
		formats := pickFormats(selectors)

		var compressed bytes.Buffer

		writer, err := c.NewWriter(&compressed, formats...)
		if err != nil {
			t.Fatalf("NewWriter(%v) error: %v", formats, err)
		}

		flusher, canFlush := writer.(interface{ Flush() error })

		// Write in fuzzer-chosen chunk sizes; an odd chunk size also flushes.
		rest := data
		for i := 0; len(rest) > 0; i++ {
			size := len(rest)
			if len(chunks) > 0 {
				size = min(len(rest), int(chunks[i%len(chunks)])*64+1)
			}

			if _, err := writer.Write(rest[:size]); err != nil {
				t.Fatalf("Write() error: %v", err)
			}

			if canFlush && size%2 == 1 {
				if err := flusher.Flush(); err != nil {
					t.Fatalf("Flush() error: %v", err)
				}
			}

			rest = rest[size:]
		}

		if err := writer.Close(); err != nil {
			t.Fatalf("Close() error: %v", err)
		}

		reader, err := c.DecompressFormat(io.NopCloser(&compressed), formats...)
		if err != nil {
			t.Fatalf("DecompressFormat(%v) error: %v", formats, err)
		}
		defer reader.Close()

		got, err := io.ReadAll(reader)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("streaming roundtrip with %v: got %d bytes, %v; want %d bytes", formats, len(got), err, len(data))
		}
	})
}

func FuzzParseQValue(f *testing.F) {
	for _, seed := range []string{"", "0", "0.5", "1", "1.000", "1.001", "0.1234", "NaN", "5e-1", ".5", "0x1p-1"} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, value string) {
		got, err := parseQValue(value)
		if err != nil {
			if !errors.Is(err, ErrInvalidQualityValue) {
				t.Fatalf("parseQValue(%q) returned an unexpected error: %v", value, err)
			}

			return
		}

		// Every accepted value is a plain decimal between 0 and 1 that ParseFloat agrees with.
		want, parseErr := strconv.ParseFloat(value, 32)
		if parseErr != nil || got < 0 || got > 1 || got != float32(want) {
			t.Fatalf("parseQValue(%q) = %v; ParseFloat gives %v, %v", value, got, want, parseErr)
		}

		if strings.ContainsAny(value, "+-eExXpPnNiI ") {
			t.Fatalf("parseQValue(%q) accepted a value outside the q-value grammar", value)
		}
	})
}
