// Package fastflux serves OmniFlux applications with fasthttp or net/http.
// NewServer selects a transport at startup. New exposes the native-only server.
package fastflux

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/valyala/fasthttp"
)

// New creates an HTTP/1.1 server for a native service. It panics at startup
// for unsupported routes or layers. Configure MaxRequestBodySize before
// serving. Bodies are buffered before dispatch, with a default 1 MiB limit.
// The request context is canceled when the handler returns.
func New(service *flux.Service) *fasthttp.Server {
	if service == nil || !service.NativeOnly() {
		panic("fastflux: expected a service with only native routes and middleware")
	}
	return newServer((&adapter{service: service}).serve)
}

func newServer(handler fasthttp.RequestHandler) *fasthttp.Server {
	return &fasthttp.Server{
		Handler:                      handler,
		ErrorHandler:                 requestError,
		NoDefaultServerHeader:        true,
		DisablePreParseMultipartForm: true,
		MaxRequestBodySize:           1 << 20,
		ReadTimeout:                  10 * time.Second,
		IdleTimeout:                  90 * time.Second,
		CloseOnShutdown:              true,
	}
}

// Parsing failures happen before the router can install its trace. Avoid
// trusting headers from a partially parsed request.
func reject(c *fasthttp.RequestCtx, status int) {
	c.Error(http.StatusText(status), status)
	trace := flux.NewContext(context.Background(), flux.Web, nil)
	c.Response.Header.Set(flux.TraceHeader, trace.TraceID())
}

func requestError(c *fasthttp.RequestCtx, err error) {
	var small *fasthttp.ErrSmallBuffer
	var netErr net.Error
	switch {
	case errors.Is(err, fasthttp.ErrBodyTooLarge):
		reject(c, http.StatusRequestEntityTooLarge)
	case errors.As(err, &small):
		reject(c, http.StatusRequestHeaderFieldsTooLarge)
	case errors.As(err, &netErr) && netErr.Timeout():
		reject(c, http.StatusRequestTimeout)
	default:
		reject(c, http.StatusBadRequest)
	}
}

type adapter struct {
	service *flux.Service
	adapted http.Handler
	pool    sync.Pool
}

type exchange struct {
	request   http.Request
	simpleURL url.URL
	header    http.Header
	response  *fasthttp.Response
	status    int
}

func (a *adapter) serve(c *fasthttp.RequestCtx) {
	h := &c.Request.Header
	if !h.IsHTTP11() || c.Request.IsBodyStream() {
		reject(c, http.StatusNotImplemented)
		return
	}
	// Preserve the original path for routing. fasthttp's normalized path
	// would collapse duplicate slashes and dot segments.
	target := string(c.RequestURI())
	if !strings.HasPrefix(target, "/") {
		reject(c, http.StatusBadRequest)
		return
	}
	path := target
	var u *url.URL
	if !simplePath(target) {
		var err error
		u, err = url.ParseRequestURI(target)
		if err != nil || strings.Contains(target, "#") {
			reject(c, http.StatusBadRequest)
			return
		}
		path = u.Path
	}
	special := len(h.PeekTrailerKeys()) != 0 || len(h.Peek("Upgrade")) != 0
	var handler http.Handler = a.service
	if a.adapted != nil {
		if special || a.service == nil {
			a.serveHTTP(c, u, target)
			return
		}
		handler = a.service.NativeHandler(string(c.Method()), path)
		if handler == nil {
			a.serveHTTP(c, u, target)
			return
		}
	} else if special {
		reject(c, http.StatusNotImplemented)
		return
	}
	x, _ := a.pool.Get().(*exchange)
	if x == nil {
		x = &exchange{header: make(http.Header)}
		x.request.Header = make(http.Header)
	}
	x.response = &c.Response
	ctx, cancel := context.WithCancel(connectionContext(c))
	defer func() {
		cancel()
		if v := recover(); v != nil {
			id := x.header.Get(flux.TraceHeader)
			c.Error("internal server error", http.StatusInternalServerError)
			if id != "" {
				c.Response.Header.Set(flux.TraceHeader, id)
			}
			slog.Error("fastflux handler panic", "trace_id", id, "route", x.request.Pattern, "stack", string(debug.Stack()))
		}
		x.simpleURL = url.URL{}
		clear(x.header)
		clear(x.request.Header)
		x.request = http.Request{Header: x.request.Header}
		x.status, x.response = 0, nil
		a.pool.Put(x)
	}()

	if u == nil {
		x.simpleURL.Path = path
		u = &x.simpleURL
	}
	fillRequest(c, &x.request, u, target, c.PostBody())
	x.request = *x.request.WithContext(ctx)
	handler.ServeHTTP(x, &x.request)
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

func fillRequest(c *fasthttp.RequestCtx, r *http.Request, u *url.URL, target string, body []byte) {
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
	r.URL, r.RequestURI = u, target
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.1", 1, 1
	r.Host = string(h.Host())
	if conn, ok := c.Conn().(*managedConn); ok {
		r.RemoteAddr = conn.remote
	} else {
		r.RemoteAddr = c.RemoteAddr().String()
	}
	r.TLS, r.Close = c.TLSConnectionState(), h.ConnectionClose()
	for k, v := range h.All() {
		switch key := http.CanonicalHeaderKey(string(k)); key {
		case "Host", "Trailer":
			continue
		case "Transfer-Encoding":
			r.TransferEncoding = append(r.TransferEncoding, string(v))
		default:
			r.Header[key] = append(r.Header[key], string(v))
		}
	}
	r.ContentLength, r.Body = int64(len(body)), http.NoBody
	if len(body) > 0 {
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	if len(r.TransferEncoding) > 0 {
		r.ContentLength = -1
	}
}

func (x *exchange) Header() http.Header { return x.header }

func (x *exchange) WriteHeader(status int) {
	if x.status != 0 {
		return
	}
	if status < 200 || status > 599 {
		panic("fastflux: expected a final response status")
	}
	x.status = status
	x.response.SetStatusCode(status)
	for k, values := range x.header {
		// fasthttp owns the framing of the fully buffered response.
		switch http.CanonicalHeaderKey(k) {
		case "Transfer-Encoding", "Content-Length", "Trailer", "Upgrade":
			continue
		}
		for _, value := range values {
			x.response.Header.Add(k, value)
		}
	}
}

func (x *exchange) Write(body []byte) (int, error) {
	if x.status == 0 {
		x.WriteHeader(http.StatusOK)
	}
	if x.status == http.StatusNoContent || x.status == http.StatusNotModified {
		return 0, http.ErrBodyNotAllowed
	}
	// Copy before returning so OmniFlux can release the encoding buffer.
	x.response.AppendBody(body)
	return len(body), nil
}
