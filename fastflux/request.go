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
	path, query, _ := strings.Cut(raw, "?")
	if simplePath(path) {
		// RawQuery is opaque to ParseRequestURI. Do not unescape it or
		// treat a second question mark as a separator.
		for i := 0; i < len(query); i++ {
			if b := query[i]; b < ' ' || b == 0x7f || b == '#' {
				return requestTarget{}, false
			}
		}
		return requestTarget{raw: raw, path: path}, true
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || strings.Contains(raw, "#") {
		return requestTarget{}, false
	}
	return requestTarget{raw: raw, path: u.Path, parsed: u}, true
}

// A slash and RFC 3986 unreserved bytes require only URL.Path. Leave
// escaping and validation of every other path to net/url.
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
		if len(target.path) < len(target.raw) {
			r.simpleURL.RawQuery = target.raw[len(target.path)+1:]
			r.simpleURL.ForceQuery = r.simpleURL.RawQuery == ""
		}
		r.URL = &r.simpleURL
	}
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.1", 1, 1
	conn, _ := c.Conn().(*managedConn)
	if conn != nil {
		r.Host = reuseString(&conn.host, h.Host())
		r.RemoteAddr = conn.remote
	} else {
		r.Host = string(h.Host())
		r.RemoteAddr = c.RemoteAddr().String()
	}
	r.TLS, r.Close = c.TLSConnectionState(), h.ConnectionClose()
	used := 0
	for k, v := range h.All() {
		// Host already lives in r.Host. Skip it before allocating a map key.
		if bytes.EqualFold(k, []byte("Host")) {
			continue
		}
		switch key := requestHeaderName(k); key {
		case "Trailer":
			continue
		case "Transfer-Encoding":
			r.TransferEncoding = append(r.TransferEncoding, string(v))
		default:
			value := conn.headerValue(key, v)
			// Most headers occur once. Cap each slice at one so appending a
			// duplicate never overwrites a neighboring header.
			if used < len(r.single) && r.Header[key] == nil {
				r.single[used][0] = value
				r.Header[key] = r.single[used][:]
				used++
			} else {
				r.Header[key] = append(r.Header[key], value)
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

// Compare against this request's bytes before reusing the last owned copy.
// Cap retention independently of the server's configurable header size.
func reuseString(last *string, value []byte) string {
	if *last == string(value) {
		return *last
	}
	s := string(value)
	if len(s) <= 256 {
		*last = s
	}
	return s
}

func (c *managedConn) headerValue(key string, v []byte) string {
	if c != nil {
		switch key {
		case "User-Agent":
			return reuseString(&c.agent, v)
		case "Accept":
			return reuseString(&c.accept, v)
		case "Accept-Encoding":
			return reuseString(&c.encoding, v)
		}
	}
	return string(v)
}

// fasthttp normally supplies canonical keys. Reuse common names without
// retaining its parser storage. Preserve net/http handling for all others.
func requestHeaderName(k []byte) string {
	switch string(k) {
	case "User-Agent":
		return "User-Agent"
	case "Accept":
		return "Accept"
	case "Accept-Encoding":
		return "Accept-Encoding"
	case "Content-Type":
		return "Content-Type"
	case "Content-Length":
		return "Content-Length"
	case "Authorization":
		return "Authorization"
	case "Cookie":
		return "Cookie"
	case "Traceparent":
		return "Traceparent"
	case "X-Trace-Id":
		return "X-Trace-Id"
	case "X-Request-Id":
		return "X-Request-Id"
	}
	return http.CanonicalHeaderKey(string(k))
}
