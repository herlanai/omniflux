package omniflux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"sync"
)

// TraceHeader is the HTTP response header carrying the current trace ID.
const TraceHeader = "X-Trace-Id"

const traceField = "trace_id"

type traceKey struct{}

// Store the immutable ID separately from mutable request values. Returning
// the pointer from Value avoids boxing a string on every log call.
type traceContext struct {
	context.Context
	id string
}

func (t *traceContext) Value(key any) any {
	if _, ok := key.(traceKey); ok {
		return t
	}
	return t.Context.Value(key)
}

// TraceID reads the current trace from any derived Go context. It returns
// an empty string outside an OmniFlux request or operation.
func TraceID(ctx context.Context) string {
	if ctx != nil {
		if t, ok := ctx.Value(traceKey{}).(*traceContext); ok {
			return t.id
		}
	}
	return ""
}

// TraceID identifies the current trace across middleware and nested calls.
// It is a correlation value, never proof of identity or authorization.
func (c Context) TraceID() string { return TraceID(c.Context) }

// Logger binds the current trace to the default slog logger, including
// for handlers that do not inspect the context passed to Handle.
func (c Context) Logger() *slog.Logger {
	log := slog.Default()
	if id := c.TraceID(); id != "" {
		return log.With(slog.String(traceField, id))
	}
	return log
}

// Amortize system entropy reads across requests. A batch has a single
// owner until Put, and the returned string never aliases the batch.
type traceBatch struct {
	data [1024]byte
	left int
}

var traceBatches = sync.Pool{New: func() any { return new(traceBatch) }}

func newTraceID() string {
	b := traceBatches.Get().(*traceBatch)
	var raw [16]byte
	for raw == [16]byte{} {
		if b.left == 0 {
			rand.Read(b.data[:])
			b.left = len(b.data)
		}
		b.left -= len(raw)
		raw = [16]byte(b.data[b.left:])
	}
	traceBatches.Put(b)
	var encoded [32]byte
	hex.Encode(encoded[:], raw[:])
	return string(encoded[:])
}

// Only accept a complete version 00 traceparent. All-zero trace and
// parent IDs are invalid. Flags must be two lowercase hex digits.
func parentID(s string) string {
	if len(s) != 55 || s[:3] != "00-" || s[35] != '-' || s[52] != '-' ||
		s[3:35] == "00000000000000000000000000000000" || s[36:52] == "0000000000000000" {
		return ""
	}
	for i := 3; i < len(s); i++ {
		b := s[i]
		if i != 35 && i != 52 && !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return ""
		}
	}
	return s[3:35]
}

func incomingTrace(h http.Header) string {
	if parents := h["Traceparent"]; len(parents) == 1 {
		if id := parentID(parents[0]); id != "" {
			return id
		}
	}
	ids := h[TraceHeader]
	if len(ids) != 1 || len(ids[0]) == 0 || len(ids[0]) > 64 || ids[0] == "00000000000000000000000000000000" {
		return ""
	}
	for _, b := range ids[0] {
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '-' || b == '_' || b == '.') {
			return ""
		}
	}
	return ids[0]
}

func withTrace(ctx context.Context, headers http.Header) context.Context {
	id := incomingTrace(headers)
	current := TraceID(ctx)
	if current != "" && (id == "" || id == current) {
		return ctx
	}
	if id == "" {
		id = newTraceID()
	}
	return &traceContext{Context: ctx, id: id}
}

// The outermost entry owns the ID, even if a later layer edits headers.
// WithContext leaves the caller's request reusable across exchanges.
func traceRequest(w http.ResponseWriter, r *http.Request) *http.Request {
	id := TraceID(r.Context())
	if id == "" {
		id = incomingTrace(r.Header)
		if id == "" {
			id = newTraceID()
		}
		r = r.WithContext(&traceContext{Context: r.Context(), id: id})
	}
	h := w.Header()
	if prev := h[TraceHeader]; len(prev) != 1 || prev[0] != id {
		h[TraceHeader] = []string{id}
	}
	return r
}
