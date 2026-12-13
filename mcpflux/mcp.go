// Package mcpflux connects OmniFlux routes to the official MCP Go SDK.
// The core HTTP package does not import this package or the SDK.
package mcpflux

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// New creates an SDK server with panic isolation on the RPC goroutine.
// Use the returned server directly to add resources, prompts and middleware.
func New(name, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: name, Version: version}, nil)
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
			var headers http.Header
			if extra := req.GetExtra(); extra != nil {
				headers = extra.Header
			}
			call := flux.NewContext(ctx, flux.MCP, headers)
			defer func() {
				if recover() != nil {
					slog.ErrorContext(call, "MCP handler panic", "trace_id", call.TraceID(), "method", method, "stack", string(debug.Stack()))
					err = errors.New("internal server error")
				}
			}()
			return next(call, method, req)
		}
	})
	return s
}

// Options configures Streamable HTTP. The zero value is stateless, accepts
// non-browser clients and rejects all requests carrying an Origin header.
type Options struct {
	// AllowedOrigins lists exact trusted origins, including scheme and port.
	AllowedOrigins []string
	// Stateful enables session IDs and server-to-client requests. Route each
	// session to its owning replica. Idle sessions expire after ten minutes.
	Stateful bool
	// MaxBodyBytes defaults to the SDK limit. Negative values are rejected.
	MaxBodyBytes int64
}

// Streamable returns a reusable MCP binding. Apply authentication with Through.
// Origin checks alone do not authenticate a caller.
func Streamable(path string, s *mcp.Server, opts Options) flux.Binding {
	if s == nil || opts.MaxBodyBytes < 0 {
		panic("mcpflux: invalid server or limit")
	}
	allowed := slices.Clone(opts.AllowedOrigins)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{
		Stateless: !opts.Stateful, SessionTimeout: 10 * time.Minute,
		MaxRequestBodyBytes: opts.MaxBodyBytes, PropagateRequestCancellation: true,
	})
	handle := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origins := r.Header.Values("Origin")
		if len(origins) > 0 && (len(origins) != 1 || origins[0] == "" || origins[0] == "null" || !slices.Contains(allowed, origins[0])) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		// A stateful session can outlive the HTTP request that opened it.
		// The SDK forwards these per-message headers to the RPC goroutine.
		if id := flux.TraceID(r.Context()); r.Header.Get(flux.TraceHeader) != id || len(r.Header.Values(flux.TraceHeader)) != 1 {
			r.Header = r.Header.Clone()
			if r.Header == nil {
				r.Header = make(http.Header)
			}
			r.Header.Set(flux.TraceHeader, id)
		}
		h.ServeHTTP(w, r)
	})
	return flux.Scope("",
		flux.HTTPMethod(http.MethodGet, path, handle),
		flux.HTTPMethod(http.MethodPost, path, handle),
		flux.HTTPMethod(http.MethodDelete, path, handle),
	)
}

// Publish explicitly advertises a typed operation as an MCP tool. HTTP
// bindings are unaffected. The SDK infers schemas from the Go types.
func Publish[In, Out any](s *mcp.Server, op flux.Operation[In, Out]) {
	if s == nil || op.Name() == "" {
		panic("mcpflux: missing server or operation")
	}
	tool := &mcp.Tool{Name: op.Name(), Description: op.Description()}
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var headers http.Header
		if extra := req.GetExtra(); extra != nil {
			headers = extra.Header
		}
		out, err := op.Invoke(flux.NewContext(ctx, flux.MCP, headers), in)
		return nil, out, err
	})
}
