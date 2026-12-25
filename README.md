# xhttp

A fork of Go's `net/http` with HTTP/1 and HTTP/2 wire header metadata,
header ordering, exact header blocks, HTTP/2 fingerprints, retry hooks,
and response completion support.

Requires Go 1.27.5 or later. Import `github.com/josexy/xhttp` instead of
`net/http`; the two packages' HTTP types are not interchangeable.

## Upstream baseline

The HTTP implementation and its internal HTTP/2 package are synchronized with
[Go 1.27.5](https://github.com/golang/go/tree/go1.27.5/src/net/http), including
the fixes since Go 1.27.0 and their regression tests. Fork-specific extensions
are retained. HPACK and HTTP utility packages still come from `golang.org/x/net`.

Go 1.27.3 updated only `crypto/x509` in the Go toolchain. Go 1.27.4 updates
`crypto/tls` (ML-DSA is no longer advertised in `signature_algorithms_cert`),
`crypto` FIPS 140 modules, `net` and the runtime; of `net/http`, only the
`MaxBytesReader` change listed below.

Go 1.27.5 changes the default key exchange order in `crypto/tls`: P-384 and P-521
precede X25519 and P-256, and the initial TLS 1.3 ClientHello has a P-384 key share
in place of the X25519 one. This changes the TLS fingerprint of a `Transport` that
does not set `TLSClientConfig.CurvePreferences`. `GODEBUG=tlsdemote256ecc=0` restores
the previous order and key shares. Its `net/http` changes are the last four listed
below.

The synchronized baseline includes:

- HTTP/2 flow control accounting, deferred HPACK encoder settings updates,
  and unread request body credit recovery.
- HTTP/2 response header sanitization: connection-specific fields are removed;
  invalid or conflicting Content-Length fields are discarded and identical
  duplicates are collapsed. Captured header blocks still describe received traffic.
- Separate limits for declared trailers, and a default ServeContent limit of
  200 byte ranges (`GODEBUG=httpservecontentmaxranges=0` disables it).
- HTTP/1 early response body close/error handling and safe trailer discarding
  while a transport drains a closed body for connection reuse.
- No HTTP connection reuse after CONNECT, even on rejection. Successful
  CONNECT responses omit HTTP body framing fields. Exact response blocks reject
  those fields instead of silently changing the supplied block.
- `httputil.ReverseProxy` rejects CONNECT (405 by default, or its ErrorHandler).
  Applications implementing CONNECT tunnels directly are unaffected by that
  ReverseProxy restriction.
- Continuation read errors are propagated by the fork's ordered header parser.
- No data race when a request body read hits a `MaxBytesReader` limit
  concurrently with the handler. The server no longer adds `Connection: close`
  to the handler's `Header` map; it closes the connection after the reply and
  writes `Connection: close` itself. Exact response blocks are still written
  unchanged, and the body is not drained before an exact response is written.
- No HTTP/2 on connections to a proxy. Requests for `http://` URLs are sent to an
  HTTP or HTTPS proxy as HTTP/1, with the HTTP/1 header order and exact blocks, and
  fail if they only have an HTTP/2 exact block. Previously, an HTTPS proxy
  supporting HTTP/2 could be pooled as if it were the target host. HTTP/2 is still
  negotiated with `https://` targets through a CONNECT tunnel.
- HTTP/2 response trailers are deduplicated once, when they are sent, so declaring
  many trailers no longer takes quadratic time.
- `Request.ParseForm`, `Request.MultipartReader` and `httputil.ReverseProxy` parse
  `Content-Type` without collecting every parameter, using a copy of the standard
  library's `internal/mediatype`. The multipart `boundary` parameter is no longer
  recognized in RFC 2231 form (`boundary*=` or `boundary*0=`).
- `golang.org/x/net` v0.64.0, which has the Punycode limit of 256 runes per label
  that Go 1.27.5 vendors. Converting long internationalized host names previously
  took quadratic time.

GODEBUG non-default usage counters are maintained locally in this fork;
standard-library `runtime/metrics` counters do not report xhttp usage.

## Validation

```sh
go test ./...
go test -race ./...
go vet ./...
go mod verify
go mod tidy -diff
git diff --check
```

Review `go fix --diff ./...` before applying automatic modernizations. Keep
unrelated modernization changes separate from upstream patch synchronization.
