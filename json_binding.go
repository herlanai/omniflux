package omniflux

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/herlanai/omniflux/internal/transport"
	"github.com/herlanai/omnison"
)

const (
	maxScratch      = 64 << 10
	maxLargeScratch = 256 << 10
)

// Long conversations can reuse the same storage for decoding and encoding.
// Bound idle large buffers to 8 MiB in total. Never allocate based solely
// on a large Content-Length or wait for a free buffer.
var largeScratch = make(chan []byte, 32)

func takeLargeScratch() []byte {
	select {
	case b := <-largeScratch:
		return b
	default:
		return nil
	}
}

func putLargeScratch(b []byte) {
	if cap(b) > maxLargeScratch {
		return
	}
	clear(b)
	select {
	case largeScratch <- b[:0]:
	default:
	}
}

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
	if b, ok := r.Body.(*transport.Body); ok {
		return decodeBytes(transport.Take(b), dst, rejectNull)
	}
	buf := requestBuffers.Get().(*bytes.Buffer)
	if r.ContentLength > maxScratch-bytes.MinRead && r.ContentLength <= maxLargeScratch {
		if large := takeLargeScratch(); large != nil {
			*buf = *bytes.NewBuffer(large)
		}
	}
	defer func() {
		if buf.Cap() <= maxScratch {
			clear(buf.Bytes())
			buf.Reset()
		} else {
			putLargeScratch(buf.Bytes())
			*buf = bytes.Buffer{}
		}
		requestBuffers.Put(buf)
	}()
	if r.ContentLength > 0 && r.ContentLength <= maxScratch-bytes.MinRead {
		buf.Grow(int(r.ContentLength) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(r.Body); err != nil {
		return err
	}
	return decodeBytes(buf.Bytes(), dst, rejectNull)
}

// Omnison owns decoded strings on both the streaming and buffered paths.
func decodeBytes(data []byte, dst any, rejectNull bool) error {
	if len(data) == 0 {
		return io.EOF
	}
	if rejectNull && bytes.Equal(bytes.Trim(data, " \n\r\t"), []byte("null")) {
		return errNullInput
	}
	return omnison.UnmarshalStrict(data, dst)
}

// Remember one bit per route, never a response or a caller-supplied size.
// Large GET responses have no request Content-Length to guide reuse.
type jsonWriter struct {
	large atomic.Bool
}

// A typed operation owns its response through Write. Public Reply bodies
// remain caller-owned and never borrow this buffer.
func (p *jsonWriter) writeResult(w http.ResponseWriter, v any) {
	if x, ok := w.(transport.Exchange); ok {
		dst := x.TakeJSON()
		body, err := omnison.Append(dst, v)
		if err != nil {
			clear(dst[len(dst):cap(dst)])
			x.WriteJSON(http.StatusInternalServerError, dst)
		} else {
			x.WriteJSON(http.StatusOK, body)
		}
		return
	}
	slot := responseBuffers.Get().(*responseBuffer)
	dst := slot.data
	large := p.large.Load()
	if large {
		if buf := takeLargeScratch(); buf != nil {
			dst = buf
		}
	}
	body, err := omnison.Append(dst, v)
	if err != nil {
		// Append can leave a partial encoding beyond the original length.
		slot.release(dst[:cap(dst)])
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if reuse := len(body) > maxScratch && cap(body) <= maxLargeScratch; reuse != large {
		p.large.Store(reuse)
	}
	w.Header()["Content-Type"] = []string{"application/json; charset=utf-8"}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	slot.release(body)
}

func (slot *responseBuffer) release(body []byte) {
	if cap(body) <= maxScratch {
		clear(body)
		// Only publish a new slice header after growth. On the common path
		// the pooled header is read-only, even while encoding and writing.
		if cap(body) != cap(slot.data) {
			clear(slot.inline[:])
			slot.data = body[:0]
		}
	} else {
		clear(slot.data[:cap(slot.data)])
		putLargeScratch(body)
	}
	responseBuffers.Put(slot)
}

// ServeJSON binds a JSON endpoint with status 200. A bare path uses GET.
// An explicit pattern such as "POST /search" selects a different method.
// Direct writes reuse temporary storage. Native middleware gets an owned Reply.
// Use Route and Reply when a handler needs to choose the status or headers.
func ServeJSON[T any](pattern string, endpoint func(Context) T) Binding {
	if endpoint == nil {
		panic("omniflux: nil JSON endpoint")
	}
	method, path := http.MethodGet, pattern
	if !strings.HasPrefix(pattern, "/") {
		method, path = splitPattern(pattern)
	}
	reply := func(c Context) Reply { return JSON(http.StatusOK, endpoint(c)) }
	return bind(method, path, reply, func(_ string, fields *[]field) http.Handler {
		var writer jsonWriter
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writer.writeResult(w, endpoint(webContext(r, fields)))
		})
	})
}

// AcceptJSON binds an operation to a JSON POST endpoint. HTTP limits belong
// on the binding. Business validation belongs on the operation.
func AcceptJSON[In, Out any](path string, op Operation[In, Out]) Binding {
	if op.run == nil {
		panic("omniflux: undefined operation")
	}
	reply := func(c Context) Reply {
		out, failure := op.accept(c)
		if failure.Status != 0 {
			return failure
		}
		return JSON(http.StatusOK, out)
	}
	return bind(http.MethodPost, path, reply, func(_ string, fields *[]field) http.Handler {
		var writer jsonWriter
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out, failure := op.accept(webContext(r, fields))
			if failure.Status != 0 {
				failure.write(w)
				return
			}
			writer.writeResult(w, out)
		})
	})
}

// accept shares input validation and error mapping between the direct writer
// and middleware that needs an owned response after next returns.
func (op Operation[In, Out]) accept(in Context) (Out, Reply) {
	var value In
	if err := decodeJSON(in.Request, &value, true); err != nil {
		var zero Out
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return zero, Empty(http.StatusRequestEntityTooLarge)
		}
		// Each Reply must own its bytes, including when middleware edits it.
		return zero, Bytes(http.StatusBadRequest, "application/json; charset=utf-8", []byte(`{"error":"invalid JSON input"}`))
	}
	out, err := op.invoke(in, value)
	if err == nil {
		return out, Reply{}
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
	return out, JSON(status, struct {
		Error string `json:"error"`
	}{err.Error()})
}
