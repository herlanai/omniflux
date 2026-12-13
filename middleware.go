package omniflux

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// MaxBody limits request reads. For chunked requests the decoder receives
// *http.MaxBytesError, which AcceptJSON maps to 413.
func MaxBody(bytes int64) Layer {
	if bytes <= 0 {
		panic("omniflux: invalid body limit")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > bytes {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, bytes)
			next.ServeHTTP(w, r)
		})
	}
}

// Capacity shares an in-flight request budget across every binding using
// this layer. Overflow is rejected immediately, without a waiting queue.
func Capacity(max int64) Layer {
	if max <= 0 {
		panic("omniflux: invalid capacity")
	}
	var active atomic.Int64
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if active.Add(1) > max {
				active.Add(-1)
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			defer active.Add(-1)
			next.ServeHTTP(w, r)
		})
	}
}

// Recover isolates panics on the serving goroutine. Committed responses
// are aborted rather than completed with a misleading success status.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = traceRequest(w, r)
		// A surrounding access observer already tracks the commit point.
		tracked, ok := w.(*trackedWriter)
		if !ok {
			tracked = &trackedWriter{ResponseWriter: w}
		}
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				slog.ErrorContext(r.Context(), "request panic", traceField, TraceID(r.Context()), "route", r.Pattern, "stack", string(debug.Stack()))
				if tracked.committed {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(tracked, r)
	})
}

// Access describes a completed HTTP exchange. Route is the matched template
// or empty for unmatched requests. Bytes excludes headers and hijacked traffic.
type Access struct {
	Method, Route string
	TraceID       string
	Status        int
	Bytes         int64
	Duration      time.Duration
	Aborted       bool
}

var accessWriters = sync.Pool{New: func() any { return new(trackedWriter) }}

// Observe calls record once per request, including aborted responses. Place
// it outside Recover to observe the final status. The callback must be safe
// for concurrent use. It receives no raw URL, query, headers or request body.
func Observe(record func(context.Context, Access)) Layer {
	if record == nil {
		panic("omniflux: nil access observer")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			r = traceRequest(w, r)
			t := accessWriters.Get().(*trackedWriter)
			*t = trackedWriter{ResponseWriter: w, status: http.StatusOK}
			done := false
			defer func() {
				event := Access{
					TraceID: TraceID(r.Context()), Method: r.Method, Route: r.Pattern,
					Status: t.status, Bytes: t.bytes, Duration: time.Since(start), Aborted: !done,
				}
				if !done && !t.committed {
					event.Status = 0
				}
				*t = trackedWriter{}
				accessWriters.Put(t)
				record(r.Context(), event)
			}()
			next.ServeHTTP(t, r)
			done = true
		})
	}
}

// AccessLog sends structured access records to the standard Go logging API.
func AccessLog(log *slog.Logger) Layer {
	if log == nil {
		log = slog.Default()
	}
	return Observe(func(ctx context.Context, e Access) {
		level := slog.LevelInfo
		if e.Aborted || e.Status >= 500 {
			level = slog.LevelError
		} else if e.Status >= 400 {
			level = slog.LevelWarn
		}
		log.LogAttrs(ctx, level, "request", slog.String(traceField, e.TraceID), slog.String("method", e.Method),
			slog.String("route", e.Route), slog.Int("status", e.Status),
			slog.Duration("duration", e.Duration), slog.Int64("bytes", e.Bytes),
			slog.Bool("aborted", e.Aborted))
	})
}

// Unwrap preserves access to transport-specific capabilities via ResponseController.
type trackedWriter struct {
	http.ResponseWriter
	committed bool
	status    int
	bytes     int64
}

func (w *trackedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *trackedWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if !w.committed && (code >= 200 || code == 101) {
		w.committed = true
		w.status = code
	}
}
func (w *trackedWriter) Write(b []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}
func (w *trackedWriter) FlushError() error {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *trackedWriter) Flush() { _ = w.FlushError() }
func (w *trackedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		if !w.committed {
			w.status = 0
		}
		w.committed = true
	}
	return conn, rw, err
}
