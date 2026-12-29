package omniflux

import (
	"context"
	"crypto/rand"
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

// Store the immutable ID separately from mutable request values. Returning
// the pointer from Value avoids boxing a string on every log call.
type traceContext struct {
	context.Context
	id transport.TraceID
}

func (t *traceContext) Value(key any) any {
	if _, ok := key.(transport.TraceKey); ok {
		return &t.id
	}
	return t.Context.Value(key)
}

// TraceID reads the current trace from any derived Go context. It returns
// an empty string outside an OmniFlux request or operation.
func TraceID(ctx context.Context) string {
	if ctx != nil {
		if id, ok := ctx.Value(transport.TraceKey{}).(*transport.TraceID); ok && id != nil {
			return string(*id)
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
	ids    string
}

var traceStreams = sync.Pool{New: func() any { return new(traceStream) }}

// Each input byte selects both lowercase hex digits in one lookup.
var traceHex = func() [256][2]byte {
	var pairs [256][2]byte
	for i := range pairs {
		hex.Encode(pairs[i][:], []byte{byte(i)})
	}
	return pairs
}()

func newTraceID() string {
	stream := traceStreams.Get().(*traceStream)
	if stream.ids == "" {
		stream.ids = stream.batch()
	}
	id := takeTraceID(&stream.ids)
	traceStreams.Put(stream)
	return id
}

func takeTraceID(ids *string) string {
	id := (*ids)[:32]
	*ids = (*ids)[32:]
	return id
}

// Encode a small batch into one immutable string. No request or response
// storage is shared, and retaining an ID keeps at most 256 bytes alive.
func (stream *traceStream) batch() string {
	const batch = 8
	if stream.left == 0 {
		var seed [32]byte
		rand.Read(seed[:])
		stream.source.Seed(seed)
		stream.left = 4096
	}
	stream.left -= batch
	var raw [16 * batch]byte
	stream.source.Read(raw[:])
	for i := 0; i < len(raw); i += 16 {
		for [16]byte(raw[i:]) == [16]byte{} {
			stream.source.Read(raw[i : i+16])
		}
	}
	var encoded [32 * batch]byte
	for i, v := range raw {
		pair := traceHex[v]
		encoded[i*2], encoded[i*2+1] = pair[0], pair[1]
	}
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
	if len(h) == 0 {
		return ""
	}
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

func requestTrace(h http.Header) string {
	if id := incomingTrace(h); id != "" {
		return id
	}
	return newTraceID()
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
	return &traceContext{Context: ctx, id: transport.TraceID(id)}
}

// Keep the response header slot separate from the immutable ID. A layer
// changing the header must never be able to rewrite the trace context.
type httpTrace struct {
	traceContext
	header [1]string
}

// The outermost entry owns the ID, even if a later layer edits headers.
func reuseTrace(h http.Header, ctx context.Context) bool {
	id := TraceID(ctx)
	if id == "" {
		return false
	}
	if prev := h[TraceHeader]; len(prev) != 1 || prev[0] != id {
		h[TraceHeader] = []string{id}
	}
	return true
}

func attachTrace(h http.Header, ctx context.Context, id string) *traceContext {
	t := &httpTrace{traceContext: traceContext{Context: ctx, id: transport.TraceID(id)}, header: [1]string{id}}
	h[TraceHeader] = t.header[:]
	return &t.traceContext
}

func traceRequest(w http.ResponseWriter, r *http.Request) *http.Request {
	h := w.Header()
	if reuseTrace(h, r.Context()) {
		return r
	}
	return r.WithContext(attachTrace(h, r.Context(), requestTrace(r.Header)))
}

// Only synchronous native handlers borrow the shallow request copy. HTTP
// layers can outlive ServeHTTP (e.g. TimeoutHandler), so they get an owned
// copy. The context and ID have independent lifetimes on both paths.
type nativeView struct {
	request http.Request
	ids     string
}

var nativeRequests = sync.Pool{New: func() any { return new(nativeView) }}

// Keep only unused generated IDs across requests. A validated inbound ID
// belongs exclusively to its caller and never enters this batch.
func (v *nativeView) traceID(h http.Header) string {
	if id := incomingTrace(h); id != "" {
		return id
	}
	if v.ids == "" {
		stream := traceStreams.Get().(*traceStream)
		v.ids = stream.batch()
		traceStreams.Put(stream)
	}
	return takeTraceID(&v.ids)
}

func (hit *target) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Pattern = hit.pattern
	if !hit.native {
		hit.handler.ServeHTTP(w, traceRequest(w, r))
		return
	}
	// FastFlux has already installed a fresh, cancellable request context.
	if x, ok := w.(transport.Exchange); ok && x.NativeRequest() == r {
		x.StartTrace(requestTrace(r.Header))
		hit.handler.ServeHTTP(w, r)
		return
	}
	h := w.Header()
	if reuseTrace(h, r.Context()) {
		hit.handler.ServeHTTP(w, r)
		return
	}
	cached := nativeRequests.Get().(*nativeView)
	t := attachTrace(h, r.Context(), cached.traceID(r.Header))
	view := &cached.request
	*view = *r.WithContext(t)
	defer func() {
		// ParseMultipartForm sets the form only on the shallow copy, so
		// the original server request cannot clean up its temporary files.
		if view.MultipartForm != nil && view.MultipartForm != r.MultipartForm {
			_ = view.MultipartForm.RemoveAll()
		}
		*view = http.Request{}
		nativeRequests.Put(cached)
	}()
	hit.handler.ServeHTTP(w, view)
}
