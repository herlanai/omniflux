// Package fastflux serves OmniFlux applications with fasthttp or net/http.
// NewServer selects a transport at startup. New exposes the native-only server.
package fastflux

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/internal/transport"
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

func (a *adapter) serve(c *fasthttp.RequestCtx) {
	h := &c.Request.Header
	if !h.IsHTTP11() || c.Request.IsBodyStream() {
		reject(c, http.StatusNotImplemented)
		return
	}
	target, ok := parseTarget(string(c.RequestURI()))
	if !ok {
		reject(c, http.StatusBadRequest)
		return
	}

	switch {
	case len(h.PeekTrailerKeys()) != 0 || len(h.Peek("Upgrade")) != 0:
		if a.adapted == nil {
			reject(c, http.StatusNotImplemented)
			return
		}
	case a.adapted == nil:
		a.serveNative(c, target, a.service)
		return
	case a.service != nil:
		if handler := a.service.NativeHandler(string(c.Method()), target.path); handler != nil {
			a.serveNative(c, target, handler)
			return
		}
	}
	a.serveHTTP(c, target)
}

// An exchange belongs to one synchronous handler. Keep the reader with
// the request so buffered POSTs do not allocate a reader and closer per call.
type exchange struct {
	in                    request
	header, requestHeader http.Header
	response              *fasthttp.Response
	status                int
}

func (a *adapter) serveNative(c *fasthttp.RequestCtx, target requestTarget, handler http.Handler) {
	x, _ := a.pool.Get().(*exchange)
	if x == nil {
		x = &exchange{header: make(http.Header), requestHeader: make(http.Header)}
	}
	x.in.Header = x.requestHeader
	x.response = &c.Response
	defer a.release(c, x)

	ctx, cancel := context.WithCancel(connectionContext(c))
	defer cancel()
	x.in.init(c, target, c.PostBody())
	x.in.Request = *x.in.WithContext(ctx)
	handler.ServeHTTP(x, &x.in.Request)
}

func (a *adapter) release(c *fasthttp.RequestCtx, x *exchange) {
	if v := recover(); v != nil {
		id := x.header.Get(flux.TraceHeader)
		c.Error("internal server error", http.StatusInternalServerError)
		if id != "" {
			c.Response.Header.Set(flux.TraceHeader, id)
		}
		slog.Error("fastflux handler panic",
			"trace_id", id, "route", x.in.Pattern, "stack", string(debug.Stack()),
		)
	}

	// Reuse only the two maps. Drop all references to the parser, body and
	// request context, including those held by the embedded URL and reader.
	if x.in.MultipartForm != nil {
		_ = x.in.MultipartForm.RemoveAll()
	}
	// A handler may have replaced Request.Header with its own map.
	clear(x.requestHeader)
	clear(x.header)
	*x = exchange{header: x.header, requestHeader: x.requestHeader}
	a.pool.Put(x)
}

func (x *exchange) NativeRequest() *http.Request { return &x.in.Request }

// WriteJSON sets the type directly on the engine, avoiding a temporary
// header slice. WriteHeader still commits the trace and any other headers.
func (x *exchange) WriteJSON(body transport.JSON) {
	x.WriteHeader(http.StatusOK)
	x.response.Header.SetContentType("application/json; charset=utf-8")
	x.response.AppendBody(body)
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
