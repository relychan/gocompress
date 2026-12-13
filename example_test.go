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


package gocompress_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/relychan/gocompress"
)

func ExampleCompressors_Negotiate() {
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")

		format, ok := gocompress.Default.Negotiate(r.Header.Get("Accept-Encoding"))
		if !ok {
			http.Error(w, "no acceptable encoding", http.StatusNotAcceptable)

			return
		}

		if format != gocompress.EncodingIdentity {
			w.Header().Set("Content-Encoding", string(format))
		}

		writer, err := gocompress.Default.NewWriter(w, format)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)

			return
		}
		defer writer.Close()

		_, _ = io.WriteString(writer, "hello")
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Encoding", "gzip, deflate, br")

	recorder := httptest.NewRecorder()
	handler(recorder, request)

	response := recorder.Result()
	defer response.Body.Close()

	body, err := gocompress.Default.Decompress(response.Body, response.Header.Get("Content-Encoding"))
	if err != nil {
		panic(err)
	}
	defer body.Close()

	data, _ := io.ReadAll(body)

	fmt.Println(response.Header.Get("Content-Encoding"), string(data))
	// Output: gzip hello
}

func ExampleCompressors_CompressFormat() {
	var compressed bytes.Buffer

	// The formats are applied in order: gzip first, then zstd.
	n, err := gocompress.Default.CompressFormat(
		&compressed,
		strings.NewReader("hello, stacked encodings"),
		gocompress.EncodingGzip,
		gocompress.EncodingZstd,
	)
	if err != nil {
		panic(err)
	}

	// The matching Content-Encoding value lists them in the same order.
	body, err := gocompress.Default.Decompress(io.NopCloser(&compressed), "gzip, zstd")
	if err != nil {
		panic(err)
	}
	defer body.Close()

	data, _ := io.ReadAll(body)

	fmt.Println(n, string(data))
	// Output: 24 hello, stacked encodings
}

func ExampleNewCompressors() {
	compressors := gocompress.NewCompressors(
		gocompress.WithPreferredOrder(gocompress.EncodingGzip),
		gocompress.WithMaxDecompressedSize(32<<20),
	)

	fmt.Println(compressors.AcceptEncoding())

	format, _ := compressors.Negotiate("zstd, gzip")
	fmt.Println(format)
	// Output:
	// gzip, zstd, deflate
	// gzip
}
