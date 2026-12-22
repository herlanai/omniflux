package fastflux

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/herlanai/omniflux/internal/transport"
	"github.com/valyala/fasthttp"
)

// Match the original target. fasthttp's normalized path collapses repeated
// slashes and dot segments, which would change OmniFlux route precedence.
type requestTarget struct {
	raw, path string
	parsed    *url.URL
}

func parseTarget(raw string) (requestTarget, bool) {
	if !strings.HasPrefix(raw, "/") {
		return requestTarget{}, false
	}
	if simplePath(raw) {
		return requestTarget{raw: raw, path: raw}, true
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || strings.Contains(raw, "#") {
		return requestTarget{}, false
	}
	return requestTarget{raw: raw, path: u.Path, parsed: u}, true
}

// A slash and RFC 3986 unreserved bytes require only URL.Path. Leave
// escaping, queries and validation of every other target to net/url.
func simplePath(path string) bool {
	for i := 0; i < len(path); i++ {
		b := path[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
			continue
		}
		switch b {
		case '/', '.', '_', '-', '~':
		default:
			return false
		}
	}
	return true
}

func connectionContext(c *fasthttp.RequestCtx) context.Context {
	if conn, ok := c.Conn().(*managedConn); ok {
		return conn.ctx
	}
	return context.Background()
}

type request struct {
	http.Request
	simpleURL url.URL
	body      transport.Body
	single    [4][1]string
}

func (r *request) init(c *fasthttp.RequestCtx, target requestTarget, body []byte) {
	h := &c.Request.Header
	// The parser owns its input bytes. Copy metadata that may outlive this
	// call, including incoming trace IDs and substrings returned by Path.
	switch string(c.Method()) {
	case http.MethodGet:
		r.Method = http.MethodGet
	case http.MethodPost:
		r.Method = http.MethodPost
	default:
		r.Method = string(c.Method())
	}
	r.RequestURI, r.URL = target.raw, target.parsed
	if r.URL == nil {
		r.simpleURL.Path = target.path
		r.URL = &r.simpleURL
	}
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.1", 1, 1
	r.Host = string(h.Host())
	if conn, ok := c.Conn().(*managedConn); ok {
		r.RemoteAddr = conn.remote
	} else {
		r.RemoteAddr = c.RemoteAddr().String()
	}
	r.TLS, r.Close = c.TLSConnectionState(), h.ConnectionClose()
	used := 0
	for k, v := range h.All() {
		// Host already lives in r.Host. Skip it before allocating a map key.
		if bytes.EqualFold(k, []byte("Host")) {
			continue
		}
		switch key := http.CanonicalHeaderKey(string(k)); key {
		case "Trailer":
			continue
		case "Transfer-Encoding":
			r.TransferEncoding = append(r.TransferEncoding, string(v))
		default:
			// Most headers occur once. Cap each slice at one so appending a
			// duplicate never overwrites a neighboring header.
			if used < len(r.single) && r.Header[key] == nil {
				r.single[used][0] = string(v)
				r.Header[key] = r.single[used][:]
				used++
			} else {
				r.Header[key] = append(r.Header[key], string(v))
			}
		}
	}
	r.ContentLength, r.Body = int64(len(body)), http.NoBody
	if len(body) > 0 {
		r.body.Reset(body)
		r.Body = &r.body
	}
	if len(r.TransferEncoding) > 0 {
		r.ContentLength = -1
	}
}
