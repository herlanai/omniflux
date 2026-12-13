package fluxlog

import (
	"context"
	"log/slog"

	flux "github.com/herlanai/omniflux"
)

// TraceHandler adds trace_id to context-aware slog records. Explicit fields
// from the framework and loggers returned by Context.Logger take precedence.
func TraceHandler(h slog.Handler) slog.Handler {
	return traceHandler{Handler: h}
}

type traceHandler struct {
	slog.Handler
	bound bool
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		if a.Key == "trace_id" {
			h.bound = true
		}
	}
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := flux.TraceID(ctx); id != "" && !h.bound {
		found := false
		r.Attrs(func(a slog.Attr) bool {
			found = a.Key == "trace_id"
			return !found
		})
		if !found {
			r = r.Clone()
			r.AddAttrs(slog.String("trace_id", id))
		}
	}
	return h.Handler.Handle(ctx, r)
}
