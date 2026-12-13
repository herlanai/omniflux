// Package fastflux runs native, buffered OmniFlux endpoints on fasthttp.
// Use the standard OmniFlux server for HTTP middleware, MCP, upgrades,
// streaming, trailers, or cancellation on client disconnect.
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
	return &fasthttp.Server{
		Handler:                      (&adapter{service: service}).serve,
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
	pool    sync.Pool
}

type exchange struct {
	request  http.Request
	header   http.Header
	response *fasthttp.Response
	status   int
}

func (a *adapter) serve(c *fasthttp.RequestCtx) {
	h := &c.Request.Header
	if !h.IsHTTP11() || len(h.PeekTrailerKeys()) != 0 || len(h.Peek("Upgrade")) != 0 || c.Request.IsBodyStream() {
		reject(c, http.StatusNotImplemented)
		return
	}
	// Preserve the original path for routing. fasthttp's normalized path
	// would collapse duplicate slashes and dot segments.
	target := string(c.RequestURI())
	u, err := url.ParseRequestURI(target)
	if err != nil || !strings.HasPrefix(target, "/") || strings.Contains(target, "#") {
		reject(c, http.StatusBadRequest)
		return
	}
	x, _ := a.pool.Get().(*exchange)
	if x == nil {
		x = &exchange{header: make(http.Header)}
		x.request.Header = make(http.Header)
	}
	x.response = &c.Response
	ctx, cancel := context.WithCancel(context.Background())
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
		clear(x.header)
		clear(x.request.Header)
		x.request = http.Request{Header: x.request.Header}
		x.status, x.response = 0, nil
		a.pool.Put(x)
	}()

	// The parser owns its input bytes. Copy metadata that may outlive this
	// call, including incoming trace IDs and substrings returned by Path.
	r := &x.request
	r.Method, r.URL, r.RequestURI = string(c.Method()), u, target
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/1.1", 1, 1
	r.Host, r.RemoteAddr = string(h.Host()), c.RemoteAddr().String()
	r.TLS, r.Close = c.TLSConnectionState(), h.ConnectionClose()
	for k, v := range h.All() {
		switch key := http.CanonicalHeaderKey(string(k)); key {
		case "Host":
			continue
		case "Transfer-Encoding":
			r.TransferEncoding = append(r.TransferEncoding, string(v))
		default:
			r.Header[key] = append(r.Header[key], string(v))
		}
	}
	body := c.PostBody()
	r.ContentLength, r.Body = int64(len(body)), http.NoBody
	if len(body) > 0 {
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	if len(r.TransferEncoding) > 0 {
		r.ContentLength = -1
	}
	*r = *r.WithContext(ctx)
	a.service.ServeHTTP(x, r)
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
