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
	"slices"
)

// Option configures a Compressors instance.
type Option func(*compressorsSettings)

type compressorsSettings struct {
	compressors map[CompressionFormat]Compressor
	// registered lists formats in registration order.
	registered          []CompressionFormat
	preferredOrder      []CompressionFormat
	maxEncodingLayers   int
	maxDecompressedSize int64
}

// WithCompressor registers a compressor for a format, or replaces the built-in one.
// Use it to add a format such as brotli, or to change a built-in format's
// compression level, e.g. WithCompressor(EncodingGzip, gzipCompressor).
// A new format is the least preferred unless WithPreferredOrder says otherwise.
//
// The format name is matched case-insensitively. It panics if compressor is nil,
// if the name is "identity" or "*", or if it is not an HTTP token (RFC 9110
// section 5.6.2): letters, digits and !#$%&'*+-.^_`|~ only. Spaces, ",", ";" and
// other characters would make the name impossible to parse back from a header.
func WithCompressor(format CompressionFormat, compressor Compressor) Option {
	name := normalizeFormat(string(format))

	if name == EncodingIdentity || name == EncodingWildcard || !isToken(string(name)) {
		panic(fmt.Sprintf("gocompress: cannot register a compressor for %q", format))
	}

	if compressor == nil {
		panic(fmt.Sprintf("gocompress: nil compressor for %q", format))
	}

	return func(s *compressorsSettings) {
		if _, ok := s.compressors[name]; !ok {
			s.registered = append(s.registered, name)
		}

		s.compressors[name] = compressor
	}
}

// WithPreferredOrder sets which formats are preferred when negotiating, and the
// order they are listed in AcceptEncoding. Listed formats come first, in the given
// order; registered formats that are not listed follow in their default order.
// Unregistered formats are ignored.
func WithPreferredOrder(formats ...CompressionFormat) Option {
	order := make([]CompressionFormat, len(formats))

	for i, format := range formats {
		order[i] = normalizeFormat(string(format))
	}

	return func(s *compressorsSettings) {
		s.preferredOrder = order
	}
}

// WithMaxEncodingLayers sets how many encodings can be stacked when compressing or
// decompressing. The default is DefaultMaxEncodingLayers. A value of 0 or less
// removes the limit.
func WithMaxEncodingLayers(n int) Option {
	return func(s *compressorsSettings) {
		s.maxEncodingLayers = n
	}
}

// WithMaxDecompressedSize limits how many bytes a decompressed reader returns.
// Reading past the limit fails with ErrDecompressedSizeExceeded. Use it when
// decompressing untrusted input, to stop decompression bombs. The default is 0,
// which means no limit. The limit only applies when at least one encoding is decoded.
func WithMaxDecompressedSize(n int64) Option {
	return func(s *compressorsSettings) {
		s.maxDecompressedSize = n
	}
}

// resolveOrder returns the registered formats, preferred ones first.
func (s *compressorsSettings) resolveOrder() []CompressionFormat {
	result := make([]CompressionFormat, 0, len(s.registered))

	for _, format := range s.preferredOrder {
		if _, ok := s.compressors[format]; ok && !slices.Contains(result, format) {
			result = append(result, format)
		}
	}

	for _, format := range s.registered {
		if !slices.Contains(result, format) {
			result = append(result, format)
		}
	}

	return result
}
