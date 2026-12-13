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
	"fmt"
	"io"
	"strings"
	"testing"
)

// benchPayload returns a JSON-like payload of about size bytes.
func benchPayload(size int) []byte {
	var sb strings.Builder

	for i := 0; sb.Len() < size; i++ {
		fmt.Fprintf(&sb, `{"id":%d,"name":"user-%d","active":%t,"score":%d},`, i, i*7, i%3 == 0, i*31%1000)
	}

	return []byte(sb.String()[:size])
}

var benchSizes = []int{1 << 10, 64 << 10}

var benchFormats = [][]CompressionFormat{
	{EncodingGzip},
	{EncodingDeflate},
	{EncodingZstd},
	{EncodingGzip, EncodingZstd},
	{EncodingDeflate, EncodingGzip, EncodingZstd},
}

func benchName(formats []CompressionFormat, size int) string {
	names := make([]string, len(formats))
	for i, format := range formats {
		names[i] = string(format)
	}

	return fmt.Sprintf("%s/%dKiB", strings.Join(names, "+"), size>>10)
}

func BenchmarkCompress(b *testing.B) {
	c := NewCompressors()

	for _, formats := range benchFormats {
		for _, size := range benchSizes {
			payload := benchPayload(size)

			b.Run(benchName(formats, size), func(b *testing.B) {
				b.SetBytes(int64(size))
				b.ReportAllocs()

				var buf bytes.Buffer

				for b.Loop() {
					buf.Reset()

					_, err := c.CompressFormat(&buf, bytes.NewReader(payload), formats...)
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkDecompress(b *testing.B) {
	c := NewCompressors()

	for _, formats := range benchFormats {
		for _, size := range benchSizes {
			var compressed bytes.Buffer

			_, err := c.CompressFormat(&compressed, bytes.NewReader(benchPayload(size)), formats...)
			if err != nil {
				b.Fatal(err)
			}

			data := compressed.Bytes()

			b.Run(benchName(formats, size), func(b *testing.B) {
				b.SetBytes(int64(size))
				b.ReportAllocs()

				for b.Loop() {
					reader, err := c.DecompressFormat(io.NopCloser(bytes.NewReader(data)), formats...)
					if err != nil {
						b.Fatal(err)
					}

					if _, err := io.Copy(io.Discard, reader); err != nil {
						b.Fatal(err)
					}

					_ = reader.Close()
				}
			})
		}
	}
}

func BenchmarkCompressParallel(b *testing.B) {
	c := NewCompressors()
	payload := benchPayload(1 << 10)

	for _, format := range []CompressionFormat{EncodingGzip, EncodingDeflate, EncodingZstd} {
		b.Run(string(format), func(b *testing.B) {
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()

			b.RunParallel(func(pb *testing.PB) {
				var buf bytes.Buffer

				for pb.Next() {
					buf.Reset()

					_, err := c.CompressFormat(&buf, bytes.NewReader(payload), format)
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
