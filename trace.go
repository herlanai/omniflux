package omniflux

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"log/slog"
	randv2 "math/rand/v2"
	"net/http"
	"sync"

	"github.com/herlanai/omniflux/internal/transport"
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

// Generate correlation IDs from independent ChaCha8 streams. A stream has
// a single owner until Put and gets a fresh crypto/rand seed at least every
// 4096 IDs. Never reuse a trace ID as a credential.
type traceStream struct {
	source randv2.ChaCha8
	left   int
}

var traceStreams = sync.Pool{New: func() any { return new(traceStream) }}

func newTraceID() string {
	stream := traceStreams.Get().(*traceStream)
	var raw [16]byte
	for raw == [16]byte{} {
		if stream.left == 0 {
			var seed [32]byte
			rand.Read(seed[:])
			stream.source.Seed(seed)
			stream.left = 4096
		}
		stream.left--
		binary.LittleEndian.PutUint64(raw[:8], stream.source.Uint64())
		binary.LittleEndian.PutUint64(raw[8:], stream.source.Uint64())
	}
	traceStreams.Put(stream)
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

// Keep the response header slot separate from the immutable ID. A layer
// changing the header must never be able to rewrite the trace context.
type httpTrace struct {
	traceContext
	header [1]string
}

// The outermost entry owns the ID, even if a later layer edits headers.
// Return nil when the request already carries the right context.
func attachTrace(w http.ResponseWriter, r *http.Request) *traceContext {
	h := w.Header()
	if id := TraceID(r.Context()); id != "" {
		if prev := h[TraceHeader]; len(prev) != 1 || prev[0] != id {
			h[TraceHeader] = []string{id}
		}
		return nil
	}
	id := incomingTrace(r.Header)
	if id == "" {
		id = newTraceID()
	}
	t := &httpTrace{traceContext: traceContext{Context: r.Context(), id: id}, header: [1]string{id}}
	h[TraceHeader] = t.header[:]
	return &t.traceContext
}

func traceRequest(w http.ResponseWriter, r *http.Request) *http.Request {
	if t := attachTrace(w, r); t != nil {
		return r.WithContext(t)
	}
	return r
}

// Only synchronous native handlers borrow the shallow request copy. HTTP
// layers can outlive ServeHTTP (e.g. TimeoutHandler), so they get an owned
// copy. The context and ID have independent lifetimes on both paths.
var nativeRequests = sync.Pool{New: func() any { return new(http.Request) }}

func (hit *target) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Pattern = hit.pattern
	t := attachTrace(w, r)
	if t == nil {
		hit.handler.ServeHTTP(w, r)
		return
	}
	if !hit.native {
		hit.handler.ServeHTTP(w, r.WithContext(t))
		return
	}
	// FastFlux already owns a private request for the duration of the call.
	if x, ok := w.(transport.Exchange); ok && x.NativeRequest() == r {
		*r = *r.WithContext(t)
		hit.handler.ServeHTTP(w, r)
		return
	}
	view := nativeRequests.Get().(*http.Request)
	*view = *r.WithContext(t)
	defer func() {
		// ParseMultipartForm sets the form only on the shallow copy, so
		// the original server request cannot clean up its temporary files.
		if view.MultipartForm != nil && view.MultipartForm != r.MultipartForm {
			_ = view.MultipartForm.RemoveAll()
		}
		*view = http.Request{}
		nativeRequests.Put(view)
	}()
	hit.handler.ServeHTTP(w, view)
}
