# AGENTS.md

Guidance for coding agents working on `github.com/relychan/gocompress`. Read [README.md](README.md) for the public API.

## What this package is

A Go library that compresses and decompresses HTTP bodies with zstd, gzip and deflate. It also parses `Accept-Encoding` (`Negotiate`) and `Content-Encoding` (`ParseContentEncoding`). It reads **untrusted input** (request headers and bodies), so treat every parser and decoder change as security-sensitive.

It is pre-1.0. Breaking changes are allowed in a minor version, but list them in the README's upgrade section. `github.com/relychan/gohttpc` depends on it.

## Layout

| File | Contents |
| --- | --- |
| `compress.go` | `Compressor` interface, `Compressors`, `NewWriter`, `CompressFormat`, `DecompressFormat`, chained writer and reader |
| `encoding.go` | Format names, `Negotiate`, `ParseContentEncoding`, q-value and token parsing |
| `options.go` | `Option`s: `WithCompressor`, `WithPreferredOrder`, limits |
| `limits.go` | Layer limit and decompressed-size limit |
| `pool.go` | Encoder and decoder pooling, and `decoderInput`, which detaches sources from pooled decoders |
| `gzip.go`, `deflate.go`, `zstd.go` | The built-in compressors and their pools |
| `*_test.go` | Unit, regression, fuzz (`fuzz_test.go`), benchmark (`bench_test.go`) and example tests |

## Commands

Run all of these before finishing a change. CI runs the same checks.

```sh
gofmt -l -s .                # must print nothing; CI checks test files too
go vet ./...
golangci-lint run ./...      # v2.16.0, config in .golangci.yml
go test -race -count=1 ./...
```

- Format with `golangci-lint fmt <files>`. Pass the files you changed: running it on the whole package rewraps unrelated test files.
- golangci-lint skips `_test.go` files, so `gofmt -s` is the only check on tests.
- Fuzz a target locally with `go test -run '^$' -fuzz '^FuzzName$' -fuzztime 30s .`. Go fuzzes one target per command.
- Benchmarks: `go test -run '^$' -bench . -benchmem -count 6 .`. Compare runs with `benchstat`.

## Conventions

- Every `.go` file starts with the Apache 2.0 header used in the existing files.
- The linter enables almost everything. Two rules catch people out:
  - `exhaustruct_v5` is active even though `exhaustruct` is disabled. Set every struct field explicitly, including `nil` and zero values, or add a constructor.
  - Each `//nolint` needs a linter name and, when it isn't obvious, a reason. The formatter can move a trailing `//nolint` onto a line where it no longer applies. Put it on the declaration instead, e.g. above a `var (` block.
- Errors are exported sentinel values (`ErrUnsupportedCompressionFormat`, `ErrInvalidQualityValue`, …) wrapped with `fmt.Errorf("%w: …")`. Don't return new error values made at runtime without a sentinel.
- Keep `go.mod` at the lowest Go version the code needs (currently `go 1.26`). Every project that imports this package must use at least that version.

## Invariants

These rules are each backed by tests. Keep them when changing the code.

### Parsing

- `Negotiate` follows RFC 9110 §12.5.3. It ignores items with an invalid q-value, and breaks ties by server preference, not header order. It returns `EncodingIdentity` when nothing better is acceptable, and `false` only when even identity is excluded.
- q-values are parsed by `parseQValue` with the exact RFC 9110 grammar. Never use `strconv.ParseFloat`: it accepts `NaN`, `.5`, `5e-1`, hex floats and more.
- `ParseContentEncoding` is strict. It keeps order, and rejects `*`, parameters, unknown names and too many layers.
- Format names are matched ASCII case-insensitively. Trim only spaces and tabs, and lower-case only ASCII letters (`normalizeFormat`). Unicode case mapping lets the Kelvin sign match `k`.
- `WithCompressor` only accepts HTTP tokens (`isToken`) and panics on anything else, including `identity` and `*`.

### Applying formats

- `""` and `identity` are no-ops (`isNoOpFormat`). They're skipped everywhere formats are applied and never count as a layer. The format from `Negotiate` must always work with `NewWriter`.
- Formats are applied left to right and removed right to left. `CompressFormat` returns the number of **uncompressed** bytes read.

### Pooling

- Encoders and decoders are pooled. A stream must return `ErrClosed` from `Write`, `Read` or `Flush` after `Close`, because its encoder or decoder may already be serving another caller. `Close` twice is safe.
- A pooled decoder must not keep its source alive. gzip and deflate read through a `decoderInput`, which `detach()` releases. zstd uses `Decoder.Reset(nil)`. `TestPooledDecoderReleasesSource` checks this with weak pointers.
- An encoder whose `Close` failed is dropped, not pooled.
- A `Compressor`'s writers and readers never close the writer or reader they wrap. `Compressors.DecompressFormat` closes the original reader, and on error it also closes every decoder it already created.

### Limits

- At most `DefaultMaxEncodingLayers` (5) stacked encodings by default.
- zstd decoders reject windows over 8 MiB (RFC 9659). They decode synchronously (`WithDecoderConcurrency(1)`) and always stream (`WithDecodeBuffersBelow(0)`). Without streaming, `*bytes.Buffer` inputs are decoded fully before `WithMaxDecompressedSize` can stop them.
- `WithMaxDecompressedSize` is **off by default** on purpose. A default cap would break callers with large bodies. Don't turn it on by default.

## When changing code

- **Bug fixes:** add a regression test. Check that it fails without the fix, for example by reverting the fix temporarily, and passes with it.
- **The klauspost/compress library:** when relying on how it behaves inside, read the source of the version pinned in `go.mod` (in `$(go env GOMODCACHE)`), not the main branch. Prefer fixes that don't depend on those internals.
- **Fuzz targets:** each target in `fuzz_test.go` needs a line in the `fuzz` job matrix in `.github/workflows/test.yaml`. Nothing checks this automatically.
- **Performance:** for hot-path changes, compare benchmarks before and after with `benchstat`. Allocations per call matter: compressing a small body takes only a few allocations.
- **CI actions:** pin each one to a full commit SHA, resolved from the action's own release tag, with the version in a trailing comment (`uses: owner/action@<sha> # vX.Y.Z`).
