// Package transport shares the synchronous FastFlux contract with the core.
// It deliberately has no dependency on a particular HTTP engine.
package transport

import (
	"bytes"
	"io"
	"net/http"
)

// JSON is an encoder destination owned by the exchange. Its named type
// keeps the optimization private to the framework's own response writers.
type JSON []byte

// TraceKey retrieves a trace ID from either engine. The private package
// type distinguishes this value from an arbitrary *string in a context.
type TraceKey struct{}
type TraceID string

// Exchange owns one native request, including multipart cleanup at return.
// StartTrace initializes its private request context before dispatch.
// TakeJSON detaches the response buffer until WriteJSON takes it back.
// A failed encoding returns the original buffer without the partial JSON.
type Exchange interface {
	NativeRequest() *http.Request
	StartTrace(id string)
	SetMediaType(string)
	TakeJSON() JSON
	WriteJSON(status int, body JSON)
}

type reader = bytes.Reader

// Body exposes the usual read and seek operations on a buffered request.
type Body struct {
	reader
	data []byte
}

// Reset borrows p until the end of the request.
func (b *Body) Reset(p []byte) {
	b.reader.Reset(p)
	b.data = p
}

// Take consumes the unread portion without copying. Only the synchronous
// decoder may borrow these bytes. Never unwrap a limit or middleware reader.
func Take(b *Body) []byte {
	n := b.Len()
	if n == 0 {
		return nil
	}
	_, _ = b.Seek(0, io.SeekEnd)
	return b.data[len(b.data)-n : len(b.data) : len(b.data)]
}

func (*Body) Close() error { return nil }
