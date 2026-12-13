// Package fluxlog provides structured access logs and a standard slog adapter.
// Importing this package does not change process-wide logging settings.
package fluxlog

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"

	flux "github.com/herlanai/omniflux"
	"github.com/rs/zerolog"
)

// New writes timestamped JSON lines synchronously. A nil output selects stderr.
// Events using Ctx automatically include the current trace_id.
// Reuse one logger across goroutines to serialize writes even on unsafe sinks.
func New(out io.Writer) zerolog.Logger {
	if out == nil {
		out = os.Stderr
	}
	// Files and Buffer already synchronize writes. Avoid a second lock.
	switch out.(type) {
	case *os.File, *Buffer:
	default:
		if out != io.Discard {
			out = zerolog.SyncWriter(out)
		}
	}
	return zerolog.New(out).Hook(traceHook{}).With().Timestamp().Logger()
}

// Slog connects standard library logging to the same output, fields and levels.
func Slog(log zerolog.Logger) *slog.Logger {
	return slog.New(TraceHandler(zerolog.NewSlogHandler(log)))
}

// Access logs one JSON event per exchange. Exact paths in skipPaths bypass
// instrumentation entirely. No proxy headers, query parameters or path values
// are copied into the event. Logger hooks can read the request context.
func Access(log zerolog.Logger, skipPaths ...string) flux.Layer {
	observe := flux.Observe(func(ctx context.Context, e flux.Access) {
		level := zerolog.InfoLevel
		if e.Aborted || e.Status >= 500 {
			level = zerolog.ErrorLevel
		} else if e.Status >= 400 {
			level = zerolog.WarnLevel
		}
		ev := log.WithLevel(level)
		if ev == nil {
			return
		}
		ev.Ctx(markedContext{ctx}).Str("trace_id", e.TraceID).Str("method", e.Method).Str("route", e.Route).
			Int("status", e.Status).Int64("bytes", e.Bytes).
			Int64("duration_ns", e.Duration.Nanoseconds()).Bool("aborted", e.Aborted).
			Msg("request")
	})
	if len(skipPaths) == 0 {
		return observe
	}
	skip := make(map[string]struct{}, len(skipPaths))
	for _, path := range skipPaths {
		skip[path] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		logged := observe(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := skip[r.URL.Path]; ok {
				next.ServeHTTP(w, r)
				return
			}
			logged.ServeHTTP(w, r)
		})
	}
}

// Buffer batches log writes under a shared lock. Use NewBuffer to construct
// one and call Flush periodically and after the server has drained.
type Buffer struct {
	mu     sync.Mutex
	writer *bufio.Writer
}

// NewBuffer creates a bounded log buffer without spawning a background worker.
// Full buffers write synchronously, applying backpressure to the caller.
func NewBuffer(out io.Writer, size int) *Buffer {
	if out == nil || size <= 0 {
		panic("fluxlog: invalid buffer output or size")
	}
	return &Buffer{writer: bufio.NewWriterSize(out, size)}
}

// Write serializes an entire record against other writers and Flush.
func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.writer.Write(p)
}

// Flush sends pending bytes to the writer without closing it.
func (b *Buffer) Flush() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.writer.Flush()
}
