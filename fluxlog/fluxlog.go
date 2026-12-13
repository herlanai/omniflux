// Package fluxlog provides structured access logs and a standard slog adapter.
// Importing this package does not change process-wide logging settings.
package fluxlog

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omnilog"
)

// New configures OmniLog to recover trace IDs from derived Go contexts.
// A nil output selects stderr. Options can override the defaults.
func New(out io.Writer, opts ...omnilog.Option) *omnilog.Logger {
	return omnilog.New(out, append([]omnilog.Option{omnilog.TraceSource(flux.TraceID)}, opts...)...)
}

// Slog exposes the same OmniLog backend through the standard library.
func Slog(log *omnilog.Logger) *slog.Logger { return log.Slog() }

// Access records one JSON event per exchange using the matched route template.
// Exact paths in skipPaths bypass observation. Configure omnilog.OnError
// on the logger to receive write failures.
func Access(log *omnilog.Logger, skipPaths ...string) flux.Layer {
	observe := flux.Observe(func(_ context.Context, e flux.Access) {
		_ = log.Access(omnilog.Access(e))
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
