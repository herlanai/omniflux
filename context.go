package omniflux

import (
	"context"
	"go/token"
	"net/http"
	"strings"
)

// Transport identifies how an operation was entered.
type Transport string

const (
	Local Transport = "local"
	Web   Transport = "http"
	MCP   Transport = "mcp"
)

// Context carries the caller's deadline, cancellation and values alongside
// transport metadata. Request is non-nil for HTTP endpoints only. Keep the
// request and its body within the lifetime of the handler.
type Context struct {
	context.Context
	Request   *http.Request
	fields    *[]field
	operation string
	remote    *remoteInfo
}

// Keep non-HTTP metadata off the hot path of ordinary web endpoints.
type remoteInfo struct {
	source  Transport
	headers http.Header
}

// Input is retained for endpoints written against the original request view.
type Input = Context

type metadataKey struct{}

// Value preserves request metadata through standard context derivation.
func (c Context) Value(key any) any {
	if _, ok := key.(metadataKey); ok {
		return c
	}
	return c.Context.Value(key)
}

// FromContext recovers invocation details without losing a derived deadline,
// cancellation signal or middleware value. Plain contexts are local calls.
func FromContext(ctx context.Context) Context {
	if c, ok := ctx.(Context); ok {
		return c
	}
	if c, ok := ctx.Value(metadataKey{}).(Context); ok {
		c.Context = ctx
		return c
	}
	return Context{Context: ctx}
}

// NewContext attaches protocol metadata to an adapter's context. Headers
// must remain read-only for the lifetime of the invocation.
func NewContext(ctx context.Context, source Transport, headers http.Header) Context {
	return Context{Context: ctx, remote: &remoteInfo{source, headers}}
}

func webContext(r *http.Request, fields *[]field) Context {
	return Context{Context: r.Context(), Request: r, fields: fields}
}

// Transport returns the entry protocol, including MCP over HTTP or stdio.
func (c Context) Transport() Transport {
	if c.remote != nil {
		return c.remote.source
	}
	if c.Request != nil {
		return Web
	}
	return Local
}

// Operation returns the active operation name, or "" for a plain route.
func (c Context) Operation() string { return c.operation }

// Header reads an inbound header when supplied by the transport.
func (c Context) Header(name string) string {
	if c.Request != nil {
		return c.Request.Header.Get(name)
	}
	if c.remote != nil {
		return c.remote.headers.Get(name)
	}
	return ""
}

// RequestID returns the inbound X-Request-ID, if present. It is untrusted
// unless a trusted gateway or middleware has validated or replaced it.
func (c Context) RequestID() string { return c.Header("X-Request-ID") }

// Pattern returns the matched HTTP template, or "" outside HTTP routes.
func (c Context) Pattern() string {
	if c.Request == nil {
		return ""
	}
	return c.Request.Pattern
}

// Path returns a named segment or the suffix matched by {name...}.
// A suffix excludes the separator slash. Unknown names return an empty string.
func (in Context) Path(name string) string {
	if in.fields == nil || in.Request == nil {
		return ""
	}
	for _, f := range *in.fields {
		if f.name == name {
			return f.read(in.Request.URL.Path)
		}
	}
	return ""
}

// Query returns the first value for a query key. For repeated lookups,
// parse Request.URL.Query once and reuse the result.
func (in Context) Query(key string) string {
	if in.Request == nil {
		return ""
	}
	return in.Request.URL.Query().Get(key)
}

// Decode reads exactly one JSON value, rejecting unknown struct fields.
// Apply MaxBody to bound input before decoding.
func (in Context) Decode(dst any) error {
	return decodeJSON(in.Request, dst, false)
}

// The first capture starts at a fixed byte offset. Other captures skip
// complete segments relative to that offset, regardless of their lengths.
type field struct {
	name         string
	offset, skip int
	last, rest   bool
}

func parseFields(path string) []field {
	var fields []field
	offset, skip := 1, 0
	parts := strings.Split(path[1:], "/")
	for i, part := range parts {
		if strings.ContainsAny(part, "{}") {
			name, ok := strings.CutPrefix(part, "{")
			inner, end := strings.CutSuffix(name, "}")
			name, rest := strings.CutSuffix(inner, "...")
			last := i == len(parts)-1
			if !ok || !end || !token.IsIdentifier(name) || rest && !last {
				panic("omniflux: invalid path field in " + path)
			}
			for _, f := range fields {
				if f.name == name {
					panic("omniflux: duplicate field " + name)
				}
			}
			fields = append(fields, field{name: name, offset: offset, skip: skip, last: last, rest: rest})
		} else if strings.HasPrefix(part, ":") || strings.HasPrefix(part, "*") {
			panic("omniflux: use {name} or {name...} in " + path)
		}
		if len(fields) == 0 {
			offset += len(part) + 1
		} else {
			skip++
		}
	}
	return fields
}

func (f field) read(path string) string {
	if f.offset > len(path) {
		return ""
	}
	value := path[f.offset:]
	if f.last && !f.rest && f.skip > 0 {
		return value[strings.LastIndexByte(value, '/')+1:]
	}
	for range f.skip {
		_, tail, ok := strings.Cut(value, "/")
		if !ok {
			return ""
		}
		value = tail
	}
	if f.last {
		return value
	}
	segment, _, _ := strings.Cut(value, "/")
	return segment
}
