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
	case len(h.PeekTrailerKeys()) != 0 || len(h.PeekCanonical([]byte("Upgrade"))) != 0:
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
	ctx                   *requestContext
	status                int
}

func (a *adapter) serveNative(c *fasthttp.RequestCtx, target requestTarget, handler http.Handler) {
	x, _ := a.pool.Get().(*exchange)
	if x == nil {
		x = &exchange{header: make(http.Header), requestHeader: make(http.Header)}
	}
	x.in.Header = x.requestHeader
	x.response = &c.Response
	x.ctx = &requestContext{Context: connectionContext(c)}
	defer a.release(c, x)
	defer x.ctx.cancel()
	x.in.Request = *x.in.WithContext(x.ctx)
	x.in.init(c, target, c.PostBody())
	handler.ServeHTTP(x, &x.in.Request)
}

func (a *adapter) release(c *fasthttp.RequestCtx, x *exchange) {
	if v := recover(); v != nil {
		id := string(x.ctx.id)
		if id == "" {
			id = x.header.Get(flux.TraceHeader)
		}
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

func (x *exchange) StartTrace(id string) { x.ctx.id = transport.TraceID(id) }

func (x *exchange) SetMediaType(value string) {
	x.response.Header.SetContentType(value)
}

// Append to the engine's buffer, preserving a prefix from a low-level
// wrapper. Return it to fasthttp before the endpoint finishes.
func (x *exchange) TakeJSON() transport.JSON {
	if x.response.IsBodyStream() {
		// As with AppendBody, close a previous stream without reading it.
		x.response.ResetBody()
	}
	return x.response.SwapBody(nil)
}

func (x *exchange) WriteJSON(status int, body transport.JSON) {
	x.WriteHeader(status)
	if status == http.StatusOK {
		x.SetMediaType("application/json; charset=utf-8")
	}
	x.response.SwapBody(body)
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
	if x.ctx.id != "" {
		if _, overridden := x.header[flux.TraceHeader]; !overridden {
			x.response.Header.SetCanonical([]byte(flux.TraceHeader), []byte(x.ctx.id))
		}
	}
	if len(x.header) == 0 {
		return
	}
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
	// Reply bodies belong to the application. Copy them before returning.
	x.response.AppendBody(body)
	return len(body), nil
}
