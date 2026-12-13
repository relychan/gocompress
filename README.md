# gocompress

Compress and decompress HTTP bodies with zstd, gzip and deflate, and negotiate encodings from `Accept-Encoding` and `Content-Encoding` headers.

- Pooled encoders and decoders, so compressing a small body costs a few hundred bytes of allocation.
- Stacked encodings (`Content-Encoding: deflate, gzip`) stream through one chain of writers.
- Safe defaults for untrusted input: at most 5 stacked encodings, and zstd windows limited to 8 MiB ([RFC 9659](https://www.rfc-editor.org/rfc/rfc9659)).
- Custom formats (e.g. brotli) and compression levels.

```sh
go get github.com/relychan/gocompress
```

## Usage

### Compress a response

`Negotiate` picks a format from the request's `Accept-Encoding`, following [RFC 9110 §12.5.3](https://www.rfc-editor.org/rfc/rfc9110#section-12.5.3).

```go
func handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Accept-Encoding")

	format, ok := gocompress.Default.Negotiate(r.Header.Get("Accept-Encoding"))
	if !ok {
		// Not even an unencoded body is acceptable to the client.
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
	defer writer.Close() // Writes the final block; does not close w.

	_, _ = io.WriteString(writer, "hello")
}
```

`Negotiate` returns `EncodingIdentity` when nothing better is acceptable, and `NewWriter` with `EncodingIdentity` or no formats passes data through unchanged. The writer also has a `Flush() error` method for streaming.

### Decompress a request or response body

```go
body, err := gocompress.Default.Decompress(r.Body, r.Header.Get("Content-Encoding"))
if err != nil {
	// errors.Is(err, gocompress.ErrUnsupportedCompressionFormat) → respond 415.
	return err
}
defer body.Close() // Releases the decoders and closes r.Body.
```

`Content-Encoding` lists encodings in the order they were applied, so `deflate, gzip` is gunzipped first, then inflated. If decoding fails, the reader has already been closed. If the header itself is invalid, the reader is left open.

### Compress with explicit formats

```go
var buf bytes.Buffer

// The formats are applied in order: gzip first, then zstd.
n, err := gocompress.Default.CompressFormat(&buf, src, gocompress.EncodingGzip, gocompress.EncodingZstd)
// n is the number of uncompressed bytes read from src.
```

`Compress(w, src, "gzip, zstd")` does the same from a `Content-Encoding` value.

## Configuration

`NewCompressors` takes options. Each instance is independent and safe for concurrent use.

```go
gzipBest, err := gocompress.NewGzipCompressor(gzip.BestCompression)
if err != nil {
	return err
}

compressors := gocompress.NewCompressors(
	// Replace a built-in format, e.g. to change its level.
	gocompress.WithCompressor(gocompress.EncodingGzip, gzipBest),
	// Add a format. It must implement gocompress.Compressor.
	gocompress.WithCompressor("br", brotliCompressor{}),
	// Preference for Negotiate and AcceptEncoding. Unlisted formats follow.
	gocompress.WithPreferredOrder("br", gocompress.EncodingZstd),
	// Fail reads past 32 MiB of decompressed data. Off by default.
	gocompress.WithMaxDecompressedSize(32 << 20),
	// Maximum stacked encodings; the default is 5, and 0 removes the limit.
	gocompress.WithMaxEncodingLayers(3),
)
```

A custom format implements `Compressor`:

```go
type Compressor interface {
	NewWriter(w io.Writer) (io.WriteCloser, error) // Close must not close w.
	NewReader(r io.Reader) (io.ReadCloser, error)  // Close must not close r.
}
```

`Compressors` takes care of closing the original reader, so a `Compressor` only has to release its own resources.

| Constructor | Levels |
| --- | --- |
| `NewGzipCompressor(level)` | `gzip.HuffmanOnly` (-2) to `gzip.BestCompression` (9), or `gzip.DefaultCompression` (-1) |
| `NewDeflateCompressor(level)` | `flate.HuffmanOnly` (-2) to `flate.BestCompression` (9), or `flate.DefaultCompression` (-1) |
| `NewZstdCompressor(level)` | standard zstd levels 1 to 22, mapped to the encoder's four speeds |

The zero values `GzipCompressor{}`, `DeflateCompressor{}` and `ZstdCompressor{}` use the default level.

## Pooled streams

Writers and readers return their encoder or decoder to a pool on `Close`. Always close them. After `Close`, any further `Write`, `Read` or `Flush` returns `ErrClosed`, because the encoder or decoder may already be serving another caller.

## Errors

| Error | When |
| --- | --- |
| `ErrUnsupportedCompressionFormat` | A format is not registered, or a `Content-Encoding` value has `*` or parameters |
| `ErrTooManyEncodingLayers` | More stacked encodings than `WithMaxEncodingLayers` allows |
| `ErrDecompressedSizeExceeded` | A read went past `WithMaxDecompressedSize` |
| `ErrInvalidCompressionLevel` | A compressor constructor got an unsupported level |
| `ErrClosed` | A writer or reader was used after `Close` |

## Upgrading from v0.2

v0.3 has breaking changes. `DefaultCompressor`, `ParseSupportedEncoding`, `IsEncodingSupported` and `CompressionEncoding` were removed.

| v0.2 | v0.3 |
| --- | --- |
| `DefaultCompressor` | `Default` |
| `ParseSupportedEncoding(acceptEncoding)` | `Negotiate(acceptEncoding)`, which returns the single best format |
| `ParseSupportedEncoding(contentEncoding)` | `ParseContentEncoding(contentEncoding)`, which is strict |
| `IsEncodingSupported(s)` | `Supports(format)`, or `ParseContentEncoding(s)` to check a whole header |
| `Compressor.Compress` / `Compressor.Decompress` | `Compressor.NewWriter` / `Compressor.NewReader(io.Reader)` |
| `GzipCompressor{}.Decompress(rc)` closes `rc` | `GzipCompressor{}.NewReader(r)` does not close `r`; `Compressors.DecompressFormat` does |
| `CompressionEncoding` | removed |
| `EncodingIdentity`, `EncodingWildcard` were untyped strings | now `CompressionFormat` |

`Compress` and `Decompress` now parse their argument as a `Content-Encoding` value: `*`, q-values and unknown formats are rejected.
