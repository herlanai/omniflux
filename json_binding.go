package omniflux

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/herlanai/omnic"
)

const maxScratch = 64 << 10

// Inline storage keeps small responses on separate backing arrays large
// enough that parallel encoders do not repeatedly update the same cache line.
type responseBuffer struct {
	data   []byte
	inline [256]byte
}

func newResponseBuffer() any {
	b := new(responseBuffer)
	b.data = b.inline[:0]
	return b
}

var (
	errNullInput    = errors.New("omniflux: null operation input")
	requestBuffers  = sync.Pool{New: func() any { return new(bytes.Buffer) }}
	responseBuffers = sync.Pool{New: newResponseBuffer}
)

func decodeJSON(r *http.Request, dst any, rejectNull bool) error {
	if r == nil || r.Body == nil {
		return io.EOF
	}
	buf := requestBuffers.Get().(*bytes.Buffer)
	defer func() {
		if buf.Cap() <= maxScratch {
			clear(buf.Bytes())
			buf.Reset()
			requestBuffers.Put(buf)
		}
	}()
	if r.ContentLength > 0 && r.ContentLength <= maxScratch-bytes.MinRead {
		buf.Grow(int(r.ContentLength) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(r.Body); err != nil {
		return err
	}
	if buf.Len() == 0 {
		return io.EOF
	}
	// Omnic owns the decoded strings, so the reader buffer can be reused.
	data := buf.Bytes()
	if rejectNull && bytes.Equal(bytes.Trim(data, " \n\r\t"), []byte("null")) {
		return errNullInput
	}
	return omnic.UnmarshalStrict(data, dst)
}

// A typed operation owns its response through Write. Public Reply bodies
// remain caller-owned and never borrow this buffer.
func writeResult(w http.ResponseWriter, v any) {
	slot := responseBuffers.Get().(*responseBuffer)
	body, err := omnic.Append(slot.data, v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header()["Content-Type"] = []string{"application/json; charset=utf-8"}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	if cap(body) <= maxScratch {
		clear(body)
		// Only publish a new slice header after growth. On the common path
		// the pooled header is read-only, even while encoding and writing.
		if cap(body) != cap(slot.data) {
			clear(slot.inline[:])
			slot.data = body[:0]
		}
		responseBuffers.Put(slot)
	}
}

// ServeJSON binds an endpoint that always returns a JSON value with status
// 200. It encodes directly into temporary storage valid until Write returns.
// Use Route and Reply when a handler needs to choose the status or headers.
func ServeJSON[T any](pattern string, endpoint func(Context) T) Binding {
	if endpoint == nil {
		panic("omniflux: nil JSON endpoint")
	}
	return bind(pattern, func(_ string, fields []field) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeResult(w, endpoint(webContext(r, &fields)))
		})
	})
}

// AcceptJSON binds an operation to a JSON POST endpoint. HTTP limits belong
// on the binding. Business validation belongs on the operation.
func AcceptJSON[In, Out any](path string, op Operation[In, Out]) Binding {
	if op.run == nil {
		panic("omniflux: undefined operation")
	}
	return bind("POST "+path, func(_ string, fields []field) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			in := webContext(r, &fields)
			var value In
			if err := decodeJSON(r, &value, true); err != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(err, &tooLarge) {
					w.WriteHeader(http.StatusRequestEntityTooLarge)
					return
				}
				JSON(http.StatusBadRequest, map[string]string{"error": "invalid JSON input"}).write(w)
				return
			}
			out, err := op.invoke(in, value)
			if err == nil {
				writeResult(w, out)
				return
			}
			status := http.StatusBadRequest
			switch err {
			case context.DeadlineExceeded:
				status = http.StatusGatewayTimeout
			case context.Canceled:
				status = http.StatusRequestTimeout
			case internalError:
				status = http.StatusInternalServerError
			}
			JSON(status, map[string]string{"error": err.Error()}).write(w)
		})
	})
}
