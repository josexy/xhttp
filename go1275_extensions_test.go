// Copyright 2026 The xhttp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !nethttpomithttp2

package http_test

import (
	"errors"
	"io"
	"mime"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/josexy/xhttp"
	"github.com/josexy/xhttp/httptest"
)

// TestHTTP2RepeatedTrailerDeclarations checks that a trailer declared more than
// once is written once in every HTTP/2 response header mode.
func TestHTTP2RepeatedTrailerDeclarations(t *testing.T) {
	const declared = "X-B, X-A, x-b, X-A"
	for _, tc := range []struct {
		name  string
		setup func(w http.ResponseWriter) error
		want  []string
	}{
		{
			name: "default",
			setup: func(w http.ResponseWriter) error {
				w.Header().Set("Trailer", declared)
				return nil
			},
			want: []string{"x-a: 1", "x-b: 2", "x-c: 3"},
		},
		{
			name: "name order",
			setup: func(w http.ResponseWriter) error {
				w.Header().Set("Trailer", declared)
				return http.SetResponseHeaderOrder(w, http.HeaderOrder{Trailers: []string{"x-c", "x-b"}})
			},
			want: []string{"x-c: 3", "x-b: 2", "x-a: 1"},
		},
		{
			name: "exact block",
			setup: func(w http.ResponseWriter) error {
				return http.WriteResponseHeaderBlock(w, http.HeaderBlock{
					Kind:       http.HeaderBlockInitial,
					ProtoMajor: 2,
					Fields: []http.HeaderField{
						{Name: ":status", Value: "200"},
						{Name: "trailer", Value: declared},
					},
				})
			},
			want: []string{"x-a: 1", "x-b: 2", "x-c: 3"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupErr := make(chan error, 1)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				err := tc.setup(w)
				setupErr <- err
				if err != nil {
					return
				}
				io.WriteString(w, "body")
				w.(http.Flusher).Flush()
				w.Header().Set("X-A", "1")
				w.Header().Set("X-B", "2")
				// X-A is declared again here, after the headers were sent.
				w.Header().Set(http.TrailerPrefix+"X-A", "1")
				w.Header().Set(http.TrailerPrefix+"X-C", "3")
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()

			resp, err := server.Client().Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if err := <-setupErr; err != nil {
				t.Fatalf("response setup: %v", err)
			}
			if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "body" {
				t.Fatalf("body = %q, %v", body, err)
			}
			blocks := http.ResponseHeaderBlocks(resp)
			last := blocks[len(blocks)-1]
			if last.Kind != http.HeaderBlockTrailer {
				t.Fatalf("last block kind = %v, want HeaderBlockTrailer", last.Kind)
			}
			var got []string
			for _, field := range last.Fields {
				got = append(got, field.Name+": "+field.Value)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("trailer block = %q, want %q", got, tc.want)
			}
		})
	}
}

// httpsProxyTest is an HTTPS proxy that would accept HTTP/2 connections, and a
// Transport that uses it and has HTTP/2 enabled.
type httpsProxyTest struct {
	tr *http.Transport

	// seen describes each request received by the proxy: its protocol, method,
	// request target, and X- fields in wire order.
	seen chan string
}

func newHTTPSProxyTest(t *testing.T) *httpsProxyTest {
	t.Helper()
	pt := &httpsProxyTest{seen: make(chan string, 10)}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		desc := []string{r.Proto, r.Method, r.RequestURI}
		for _, field := range http.RequestHeaderBlocks(r)[0].Fields {
			if strings.HasPrefix(strings.ToLower(field.Name), "x-") {
				desc = append(desc, field.Name+"="+field.Value)
			}
		}
		pt.seen <- strings.Join(desc, " ")
		if r.Method == "CONNECT" {
			tunnelForTest(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	proxyURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	pt.tr = server.Client().Transport.(*http.Transport)
	pt.tr.Proxy = http.ProxyURL(proxyURL)
	t.Cleanup(pt.tr.CloseIdleConnections)
	return pt
}

func (pt *httpsProxyTest) wantSeen(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-pt.seen:
		if got != want {
			t.Errorf("proxy received %q, want %q", got, want)
		}
	default:
		t.Errorf("proxy received no request, want %q", want)
	}
}

func (pt *httpsProxyTest) wantNoneSeen(t *testing.T) {
	t.Helper()
	select {
	case got := <-pt.seen:
		t.Errorf("proxy received unexpected request %q", got)
	default:
	}
}

// tunnelForTest serves a CONNECT request.
func tunnelForTest(w http.ResponseWriter, r *http.Request) {
	target, err := net.Dial("tcp", r.Host)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer target.Close()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
	go func() {
		io.Copy(target, conn)
		target.Close()
	}()
	io.Copy(conn, target)
}

func newRequestForTest(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func withExactBlockForTest(t *testing.T, req *http.Request, protoMajor int) *http.Request {
	t.Helper()
	block := http.HeaderBlock{Kind: http.HeaderBlockInitial, ProtoMajor: protoMajor}
	if protoMajor == 1 {
		block.Fields = []http.HeaderField{
			{Name: "Host", Value: req.URL.Host},
			{Name: "X-Block", Value: "h1"},
		}
	} else {
		block.Fields = []http.HeaderField{
			{Name: ":method", Value: req.Method},
			{Name: ":scheme", Value: req.URL.Scheme},
			{Name: ":authority", Value: req.URL.Host},
			{Name: ":path", Value: req.URL.Path},
			{Name: "x-block", Value: "h2"},
		}
	}
	req, err := http.WithRequestHeaderBlocks(req, block, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// TestHTTPSProxyPlainTargetUsesHTTP1 checks that requests for http:// URLs are
// sent to an HTTPS proxy as HTTP/1, with the HTTP/1 header order and blocks,
// even if the proxy supports HTTP/2.
func TestHTTPSProxyPlainTargetUsesHTTP1(t *testing.T) {
	const target = "http://example.test/path"

	t.Run("name order", func(t *testing.T) {
		pt := newHTTPSProxyTest(t)
		req := newRequestForTest(t, target)
		req.Header.Set("X-First", "1")
		req.Header.Set("X-Second", "2")
		req, err := http.WithRequestHeaderOrder(req, http.HeaderOrder{Headers: []string{"x-second", "x-first"}})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := pt.tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		pt.wantSeen(t, "HTTP/1.1 GET "+target+" X-Second=2 X-First=1")
	})

	t.Run("exact blocks for both protocols", func(t *testing.T) {
		pt := newHTTPSProxyTest(t)
		req := newRequestForTest(t, target)
		req = withExactBlockForTest(t, req, 1)
		req = withExactBlockForTest(t, req, 2)
		resp, err := pt.tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		pt.wantSeen(t, "HTTP/1.1 GET "+target+" X-Block=h1")
	})

	t.Run("exact block for HTTP/2 only", func(t *testing.T) {
		pt := newHTTPSProxyTest(t)
		req := withExactBlockForTest(t, newRequestForTest(t, target), 2)
		resp, err := pt.tr.RoundTrip(req)
		if err == nil {
			resp.Body.Close()
			t.Fatal("HTTP/2 exact block unexpectedly sent to the proxy")
		}
		if !strings.Contains(err.Error(), "negotiated HTTP/1") {
			t.Errorf("RoundTrip error = %v, want a protocol mismatch", err)
		}
		pt.wantNoneSeen(t)
	})

	t.Run("ClientConn", func(t *testing.T) {
		pt := newHTTPSProxyTest(t)
		cc, err := pt.tr.NewClientConn(t.Context(), "http", "example.test:80")
		if err != nil {
			t.Fatal(err)
		}
		defer cc.Close()
		resp, err := cc.RoundTrip(withExactBlockForTest(t, newRequestForTest(t, target), 1))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		pt.wantSeen(t, "HTTP/1.1 GET "+target+" X-Block=h1")
	})
}

// TestHTTPSProxyTunnelUsesHTTP2 checks that HTTP/2 is still negotiated with an
// https:// target through a CONNECT tunnel, and that the tunneled connection is
// reused for the target.
func TestHTTPSProxyTunnelUsesHTTP2(t *testing.T) {
	seen := make(chan string, 1)
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Proto + " " + r.Header.Get("X-Block")
		w.WriteHeader(http.StatusNoContent)
	}))
	target.EnableHTTP2 = true
	target.StartTLS()
	defer target.Close()

	pt := newHTTPSProxyTest(t)
	for i := range 2 {
		req := newRequestForTest(t, target.URL+"/")
		req = withExactBlockForTest(t, req, 1)
		req = withExactBlockForTest(t, req, 2)
		resp, err := pt.tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		resp.Body.Close()
		if got, want := <-seen, "HTTP/2.0 h2"; got != want {
			t.Errorf("request %d: target received %q, want %q", i, got, want)
		}
	}
	host := strings.TrimPrefix(target.URL, "https://")
	pt.wantSeen(t, "HTTP/1.1 CONNECT "+host)
	pt.wantNoneSeen(t)
}

// TestParseFormInvalidMediaParameter checks that ParseForm reports the mime
// package's error value, although media types are parsed by an internal copy of
// the standard library's parser.
func TestParseFormInvalidMediaParameter(t *testing.T) {
	req := httptest.NewRequest("POST", "/", strings.NewReader("a=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; bogus")
	if err := req.ParseForm(); !errors.Is(err, mime.ErrInvalidMediaParameter) {
		t.Errorf("ParseForm error = %v, want %v", err, mime.ErrInvalidMediaParameter)
	}
	if got := req.PostForm.Get("a"); got != "1" {
		t.Errorf("PostForm[a] = %q, want 1", got)
	}
}
