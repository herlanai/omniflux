package fastflux

import (
	"bytes"
	"context"
	"net/http"
	"net/url"

	flux "github.com/herlanai/omniflux"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"
)

func mixedServer(handler http.Handler, service *flux.Service) *fasthttp.Server {
	// Recover also establishes the trace for uncompiled handlers.
	a := &adapter{service: service, adapted: flux.Recover(handler)}
	return newServer(a.serve)
}

// Only HTTP handlers, misses and special requests pay for the adaptor's
// goroutine and pipe. Own the request before the first Flush or Hijack:
// the handler may still be running when the transport releases RequestCtx.
func (a *adapter) serveHTTP(c *fasthttp.RequestCtx, u *url.URL, target string) {
	if u == nil {
		u = &url.URL{Path: target}
	}
	r := &http.Request{Header: make(http.Header)}
	fillRequest(c, r, u, target, bytes.Clone(c.PostBody()))
	base := connectionContext(c)
	fasthttpadaptor.NewFastHTTPHandlerFunc(func(w http.ResponseWriter, borrowed *http.Request) {
		ctx, cancel := context.WithCancel(base)
		defer cancel()
		r.Trailer = borrowed.Trailer
		r = r.WithContext(ctx)
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		a.adapted.ServeHTTP(&streamWriter{ResponseWriter: w}, r)
	})(c)
}

// The adaptor buffers everything until Flush. Bound that buffer for large
// downloads (including http.FileServer) even when the handler uses io.Copy.
// ResponseController follows Unwrap for flushes, deadlines and hijacking.
type streamWriter struct {
	http.ResponseWriter
	buffered int
}

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *streamWriter) Write(p []byte) (int, error) {
	if w.buffered >= 0 {
		w.buffered += len(p)
		if w.buffered > 32<<10 {
			if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
				return 0, err
			}
			w.buffered = -1
		}
	}
	return w.ResponseWriter.Write(p)
}
