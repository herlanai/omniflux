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
			call := messageContext(ctx, req)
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

// A session can span many requests. Always read metadata from this message,
// even when a parent context or a third-party server already carries MCP data.
func messageContext(ctx context.Context, req mcp.Request) flux.Context {
	var headers http.Header
	if extra := req.GetExtra(); extra != nil {
		headers = extra.Header
	}
	return flux.NewContext(ctx, flux.MCP, headers)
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
	// JSONResponse requests a single JSON reply for ordinary RPC calls.
	// Leave it off for tools that stream progress on the request.
	JSONResponse bool
}

// Streamable returns a reusable MCP binding. Apply authentication with Through.
// Origin checks alone do not authenticate a caller.
func Streamable(path string, s *mcp.Server, opts Options) flux.Binding {
	if s == nil || opts.MaxBodyBytes < 0 {
		panic("mcpflux: invalid server or limit")
	}
	allowed := slices.Clone(opts.AllowedOrigins)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{
		Stateless:                    !opts.Stateful,
		JSONResponse:                 opts.JSONResponse,
		SessionTimeout:               10 * time.Minute,
		MaxRequestBodyBytes:          opts.MaxBodyBytes,
		PropagateRequestCancellation: true,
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

// ToolOptions describes a tool to agents without changing its HTTP binding.
type ToolOptions[Out any] struct {
	Title string
	// Annotations are discovery hints. Always enforce permissions separately.
	Annotations *mcp.ToolAnnotations
	// Text can summarize a successful object result for clients that consume
	// StructuredContent. By default the SDK also sends the full JSON as text.
	// Returning an empty string preserves that fallback. Text must be safe
	// for concurrent calls and must leave the output unchanged.
	Text func(Out) string
}

// Publish explicitly advertises a typed operation as an MCP tool. HTTP
// bindings are unaffected. The SDK infers schemas from the Go types.
func Publish[In, Out any](s *mcp.Server, op flux.Operation[In, Out]) {
	PublishWith(s, op, ToolOptions[Out]{})
}

// PublishWith adds discovery hints and optional text to a typed tool. The SDK
// still validates input and output and provides the full structured result.
func PublishWith[In, Out any](s *mcp.Server, op flux.Operation[In, Out], opts ToolOptions[Out]) {
	if s == nil || op.Name() == "" {
		panic("mcpflux: missing server or operation")
	}
	tool := &mcp.Tool{Name: op.Name(), Description: op.Description(), Title: opts.Title}
	if opts.Annotations != nil {
		a := *opts.Annotations
		if a.OpenWorldHint != nil {
			v := *a.OpenWorldHint
			a.OpenWorldHint = &v
		}
		if a.DestructiveHint != nil {
			v := *a.DestructiveHint
			a.DestructiveHint = &v
		}
		tool.Annotations = &a
	}
	text := opts.Text
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := op.Invoke(messageContext(ctx, req), in)
		if err != nil || text == nil {
			return nil, out, err
		}
		summary := text(out)
		if summary == "" {
			return nil, out, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: summary}}}, out, nil
	})
}
