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
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// CompressionFormat represents a compression format enumeration.
type CompressionFormat string

const (
	// EncodingIdentity indicates the identity function (that is, without modification or compression).
	// This value is always considered as acceptable, even if omitted.
	EncodingIdentity = "identity"
	// EncodingWildcard matches any content encoding not already listed in the header.
	// This is the default value if the header is not present.
	EncodingWildcard = "*"
)

var (
	// ErrUnsupportedCompressionFormat occurs when the compression format is not supported.
	ErrUnsupportedCompressionFormat = errors.New("unsupported compression format")
	// ErrInvalidQualityValue occurs when the q parameter is not a number between 0 and 1.
	ErrInvalidQualityValue = errors.New("invalid quality value")
)

// CompressionEncoding represents the parsed compression encoding from string.
type CompressionEncoding struct {
	Format       CompressionFormat
	QualityValue float32
	Index        int32
}

// AcceptEncoding returns the Accept-Encoding header with supported compression encodings.
func (c Compressors) AcceptEncoding() string {
	return c.acceptEncoding
}

// IsEncodingSupported checks if the input encoding is supported.
func (c Compressors) IsEncodingSupported(encoding string) bool {
	results, _ := c.ParseSupportedEncoding(encoding)

	return len(results) > 0
}

// ParseSupportedEncoding returns the supported encodings from the input string.
// The priority order is determined by quality value, or the left-to-right order for the same weight in the header.
// The server generally selects the first encoding listed that it also supports.
// Encodings with q=0 are not acceptable and are left out.
// The wildcard alone returns every supported format, most preferred first.
// Return the first error if there is any.
func (c Compressors) ParseSupportedEncoding( //nolint:cyclop
	encoding string,
) ([]CompressionFormat, error) {
	encoding = strings.TrimSpace(encoding)
	if encoding == "" {
		return nil, nil
	}

	encoding = strings.ToLower(encoding)
	if encoding == EncodingIdentity {
		return nil, nil
	}

	if encoding == EncodingWildcard {
		return slices.Clone(c.preferred), nil
	}

	compressionFormat := CompressionFormat(encoding)

	_, ok := c.compressors[compressionFormat]
	if ok {
		return []CompressionFormat{compressionFormat}, nil
	}

	var err error

	parts := strings.Split(encoding, ",")
	encodings := make([]CompressionEncoding, 0, len(parts))

	for i, part := range parts {
		enc, ok, partErr := c.parseEncodingPart(part, int32(i))
		if partErr != nil && err == nil {
			err = partErr
		}

		if ok {
			encodings = append(encodings, enc)
		}
	}

	slices.SortFunc(encodings, func(a, b CompressionEncoding) int {
		if a.QualityValue == b.QualityValue {
			return int(a.Index - b.Index)
		}

		if a.QualityValue < b.QualityValue {
			return 1
		}

		return -1
	})

	results := make([]CompressionFormat, len(encodings))

	for i, enc := range encodings {
		results[i] = enc.Format
	}

	return results, err
}

// parseEncodingPart parses one comma-separated item of an encoding header.
// It reports false when the item should be left out of the results.
// An error is still returned with a usable item when only its quality value is invalid.
func (c Compressors) parseEncodingPart(
	part string,
	index int32,
) (CompressionEncoding, bool, error) {
	var zero CompressionEncoding

	part = strings.TrimSpace(part)

	rawParams := strings.Split(part, ";")

	enc := strings.TrimSpace(rawParams[0])
	if enc == "" || enc == EncodingIdentity || enc == EncodingWildcard {
		return zero, false, nil
	}

	format := CompressionFormat(enc)

	if _, ok := c.compressors[format]; !ok {
		return zero, false, fmt.Errorf("%w: %s", ErrUnsupportedCompressionFormat, enc)
	}

	quality, err := parseQualityParam(rawParams[1:])
	if err != nil {
		// Relax the parse error and give the encoding the lowest priority.
		return CompressionEncoding{
			Format:       format,
			QualityValue: -1,
			Index:        index,
		}, true, fmt.Errorf(
			"failed to parse quality value of compression format %s: %w",
			enc,
			err,
		)
	}

	// q=0 means "not acceptable".
	if quality == 0 {
		return zero, false, nil
	}

	return CompressionEncoding{
		Format:       format,
		QualityValue: quality,
		Index:        index,
	}, true, nil
}

func parseQualityParam(params []string) (float32, error) {
	var quality float64 = 1

	for _, param := range params {
		key, value, present := strings.Cut(param, "=")
		if !present {
			continue
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)

		if key != "q" || value == "" {
			continue
		}

		q, err := strconv.ParseFloat(value, 32)
		if err != nil {
			return 0, err
		}

		if q < 0 || q > 1 {
			return 0, fmt.Errorf("%w: %s", ErrInvalidQualityValue, value)
		}

		quality = q
	}

	return float32(quality), nil
}
