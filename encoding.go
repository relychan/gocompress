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
	"strings"
)

// CompressionFormat is the name of a content coding, such as "gzip".
type CompressionFormat string

const (
	// EncodingIdentity means no encoding. It is always acceptable in Accept-Encoding
	// unless excluded with q=0, and is ignored in Content-Encoding.
	EncodingIdentity CompressionFormat = "identity"
	// EncodingWildcard matches, in Accept-Encoding, any encoding not listed on its own.
	// It is not valid in Content-Encoding.
	EncodingWildcard CompressionFormat = "*"
)

var (
	// ErrUnsupportedCompressionFormat occurs when the compression format is not supported.
	ErrUnsupportedCompressionFormat = errors.New("unsupported compression format")
	// ErrInvalidQualityValue occurs when the q parameter is not a number between 0 and 1.
	ErrInvalidQualityValue = errors.New("invalid quality value")
	// ErrInvalidCompressionLevel occurs when a compressor is created with an unsupported level.
	ErrInvalidCompressionLevel = errors.New("invalid compression level")
)

// isNoOpFormat reports whether a format leaves data unchanged: the empty format
// and identity, which Negotiate returns when no compression is wanted.
// They are skipped wherever formats are applied, and never count as a layer.
func isNoOpFormat(format CompressionFormat) bool {
	return format == "" || format == EncodingIdentity
}

// formatAliases maps legacy names to their standard format.
// RFC 9110 section 8.4.1.3 says x-gzip should be treated as gzip.
var formatAliases = map[string]CompressionFormat{ //nolint:gochecknoglobals
	"x-gzip": EncodingGzip,
}

// normalizeFormat trims and lower-cases a format name and resolves aliases.
// HTTP tokens are ASCII, so only spaces and tabs are trimmed and only ASCII
// letters are lower-cased: Unicode case mapping would let, for example, the
// Kelvin sign (U+212A) match an ASCII "k".
func normalizeFormat(name string) CompressionFormat {
	name = asciiLower(strings.Trim(name, " \t"))

	if alias, ok := formatAliases[name]; ok {
		return alias
	}

	return CompressionFormat(name)
}

// asciiLower lower-cases ASCII letters only. It does not allocate when there is nothing to change.
func asciiLower(s string) string {
	upper := strings.IndexFunc(s, func(r rune) bool { return r >= 'A' && r <= 'Z' })
	if upper < 0 {
		return s
	}

	b := []byte(s)

	for i := upper; i < len(b); i++ {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}

	return string(b)
}

// isToken reports whether s is an HTTP token (RFC 9110 section 5.6.2), the syntax
// of content-coding names. Anything else, such as ",", ";", spaces or non-ASCII
// characters, would be split or rejected when headers are parsed.
func isToken(s string) bool {
	if s == "" {
		return false
	}

	for i := range len(s) {
		if !isTokenChar(s[i]) {
			return false
		}
	}

	return true
}

func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	default:
		return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
	}
}

// Negotiate picks the format to compress a response with, from a request's
// Accept-Encoding value, following RFC 9110 section 12.5.3:
//   - The format with the highest q-value wins. Ties go to the order of Formats,
//     not the order in the header, which carries no meaning.
//   - "*" sets the q-value of every registered format not listed on its own.
//   - Formats with q=0, unregistered formats and items with an invalid q-value are ignored.
//   - EncodingIdentity is returned when no format is acceptable, or when identity is
//     listed with a higher q-value than every format. An empty value also returns it.
//
// It returns false only when nothing is acceptable, not even identity
// (e.g. "identity;q=0" or "*;q=0"); a server should then respond with 406 Not
// Acceptable or send the body unencoded anyway.
func (c Compressors) Negotiate(acceptEncoding string) (CompressionFormat, bool) {
	if strings.TrimSpace(acceptEncoding) == "" {
		return EncodingIdentity, true
	}

	accepted := c.parseAcceptEncoding(acceptEncoding)
	best, bestQuality := accepted.best()

	switch {
	case best >= 0 && accepted.identity <= bestQuality:
		return c.preferred[best], true
	case accepted.identity > 0:
		return EncodingIdentity, true
	case accepted.identity == qualityUnset && accepted.wildcard != 0:
		// Identity is acceptable unless excluded explicitly or by "*;q=0".
		return EncodingIdentity, true
	default:
		return "", false
	}
}

// qualityUnset marks a format that the Accept-Encoding value does not list.
const qualityUnset = -1

// acceptedQualities holds the q-values from an Accept-Encoding value.
type acceptedQualities struct {
	// formats follows the order of Compressors.preferred.
	formats  []float32
	wildcard float32
	identity float32
}

func (c Compressors) parseAcceptEncoding(acceptEncoding string) acceptedQualities {
	accepted := acceptedQualities{
		formats:  make([]float32, len(c.preferred)),
		wildcard: qualityUnset,
		identity: qualityUnset,
	}

	for i := range accepted.formats {
		accepted.formats[i] = qualityUnset
	}

	for item := range strings.SplitSeq(acceptEncoding, ",") {
		name, params, _ := strings.Cut(item, ";")

		format := normalizeFormat(name)
		if format == "" {
			continue
		}

		quality, err := parseQualityParam(strings.Split(params, ";"))
		if err != nil {
			continue
		}

		if format == EncodingWildcard {
			accepted.wildcard = quality
		} else if format == EncodingIdentity {
			accepted.identity = quality
		} else if i := slices.Index(c.preferred, format); i >= 0 && accepted.formats[i] == qualityUnset {
			accepted.formats[i] = quality
		}
	}

	return accepted
}

// best returns the index of the most acceptable format and its q-value, or -1
// when no format is acceptable. Ties go to the lower index, the preferred format.
func (a acceptedQualities) best() (int, float32) {
	best := -1
	bestQuality := float32(0)

	for i, quality := range a.formats {
		if quality == qualityUnset {
			quality = a.wildcard
		}

		if quality > bestQuality {
			best = i
			bestQuality = quality
		}
	}

	return best, bestQuality
}

// ParseContentEncoding parses a Content-Encoding value into the formats that were
// applied, in order. Names are matched case-insensitively, "x-gzip" is read as gzip,
// and "identity" and empty items are skipped. Join several header lines with ", "
// before parsing.
//
// Unlike Accept-Encoding, a Content-Encoding value cannot use "*" or parameters such
// as q-values, so they fail with ErrUnsupportedCompressionFormat, as does any
// unregistered format. More formats than WithMaxEncodingLayers allows fail with
// ErrTooManyEncodingLayers.
func (c Compressors) ParseContentEncoding(contentEncoding string) ([]CompressionFormat, error) {
	var formats []CompressionFormat

	for item := range strings.SplitSeq(contentEncoding, ",") {
		format := normalizeFormat(item)
		if format == "" || format == EncodingIdentity {
			continue
		}

		if !c.Supports(format) {
			return nil, fmt.Errorf(
				"%w: %s",
				ErrUnsupportedCompressionFormat,
				strings.TrimSpace(item),
			)
		}

		// Stop early, so a long header cannot make us allocate.
		if c.maxEncodingLayers > 0 && len(formats) == c.maxEncodingLayers {
			return nil, fmt.Errorf(
				"%w: more than %d",
				ErrTooManyEncodingLayers,
				c.maxEncodingLayers,
			)
		}

		formats = append(formats, format)
	}

	return formats, nil
}

// parseQualityParam returns the q-value from the parameters of an Accept-Encoding
// item, or 1 when there is none. Other parameters are ignored.
func parseQualityParam(params []string) (float32, error) {
	var quality float32 = 1

	for _, param := range params {
		key, value, hasValue := strings.Cut(param, "=")
		if !strings.EqualFold(strings.TrimSpace(key), "q") {
			continue
		}

		if !hasValue {
			return 0, fmt.Errorf("%w: q without a value", ErrInvalidQualityValue)
		}

		q, err := parseQValue(strings.TrimSpace(value))
		if err != nil {
			return 0, err
		}

		quality = q
	}

	return quality, nil
}

// parseQValue parses a q-value with the grammar of RFC 9110 section 12.4.2:
//
//	qvalue = ( "0" [ "." 0*3DIGIT ] ) / ( "1" [ "." 0*3("0") ] )
//
// strconv.ParseFloat is not used, because it accepts values HTTP does not allow,
// such as "", "NaN", ".5", "+0.5", "5e-1", "0x1p-1" and more than three decimals.
func parseQValue(value string) (float32, error) {
	const (
		// Count in thousandths, so equal q-values always compare equal.
		scale       = 1000
		maxDecimals = 3
	)

	whole, fraction, _ := strings.Cut(value, ".")
	if (whole != "0" && whole != "1") || len(fraction) > maxDecimals {
		return 0, fmt.Errorf("%w: %q", ErrInvalidQualityValue, value)
	}

	thousandths := int(whole[0]-'0') * scale
	place := scale

	for _, digit := range []byte(fraction) {
		// After "1", only zeros are allowed: the maximum is 1.000.
		if digit < '0' || digit > '9' || (whole == "1" && digit != '0') {
			return 0, fmt.Errorf("%w: %q", ErrInvalidQualityValue, value)
		}

		place /= 10
		thousandths += int(digit-'0') * place
	}

	return float32(thousandths) / scale, nil
}
