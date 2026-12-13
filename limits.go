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
	"io"
)

// DefaultMaxEncodingLayers is the default limit on how many encodings can be stacked
// in one Content-Encoding value. It matches curl's limit, which was added after
// CVE-2022-32206: unbounded stacking lets a client multiply a decompression bomb
// and force the server to create a decoder per layer.
const DefaultMaxEncodingLayers = 5

var (
	// ErrTooManyEncodingLayers occurs when more encodings are stacked than the limit allows.
	ErrTooManyEncodingLayers = errors.New("too many content encoding layers")
	// ErrDecompressedSizeExceeded occurs when the decompressed data is larger than the limit.
	ErrDecompressedSizeExceeded = errors.New("decompressed size exceeds the limit")
)

// Option configures a Compressors instance.
type Option func(*Compressors)

// WithMaxEncodingLayers sets how many encodings can be stacked when compressing or
// decompressing. The default is DefaultMaxEncodingLayers. A value of 0 or less
// removes the limit.
func WithMaxEncodingLayers(n int) Option {
	return func(c *Compressors) {
		c.maxEncodingLayers = n
	}
}

// WithMaxDecompressedSize limits how many bytes a decompressed reader returns.
// Reading past the limit fails with ErrDecompressedSizeExceeded. Use it when
// decompressing untrusted input, to stop decompression bombs. The default is 0,
// which means no limit. The limit only applies when at least one encoding is decoded.
func WithMaxDecompressedSize(n int64) Option {
	return func(c *Compressors) {
		c.maxDecompressedSize = n
	}
}

// checkEncodingLayers returns an error when formats has more non-empty entries than allowed.
func (c Compressors) checkEncodingLayers(formats []CompressionFormat) error {
	if c.maxEncodingLayers <= 0 || len(formats) <= c.maxEncodingLayers {
		return nil
	}

	layers := 0

	for _, format := range formats {
		if format != "" {
			layers++
		}
	}

	if layers > c.maxEncodingLayers {
		return fmt.Errorf("%w: %d > %d", ErrTooManyEncodingLayers, layers, c.maxEncodingLayers)
	}

	return nil
}

// limitedReadCloser returns at most remaining bytes, then fails with
// ErrDecompressedSizeExceeded instead of a silent EOF, so truncated data is
// never mistaken for the whole body.
type limitedReadCloser struct {
	reader    io.ReadCloser
	remaining int64
	err       error
}

func (l *limitedReadCloser) Read(p []byte) (int, error) {
	if l.err != nil {
		return 0, l.err
	}

	if len(p) == 0 {
		return 0, nil
	}

	// Read one byte more than allowed, to tell "exactly at the limit" from "over it".
	if int64(len(p))-1 > l.remaining {
		p = p[:l.remaining+1]
	}

	n, err := l.reader.Read(p)
	if int64(n) <= l.remaining {
		l.remaining -= int64(n)

		return n, err
	}

	n = int(l.remaining)
	l.remaining = 0
	l.err = ErrDecompressedSizeExceeded

	return n, l.err
}

func (l *limitedReadCloser) Close() error {
	return l.reader.Close()
}
