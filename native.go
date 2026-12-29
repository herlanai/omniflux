package omniflux

import (
	"net/http"
	"reflect"
)

// Next invokes the rest of a native middleware chain synchronously.
// Call it once to continue, or return a Reply without calling it to stop.
type Next = Endpoint

// Middleware runs after route matching and can inspect or replace a Reply.
// If next enters a standard HTTP layer or handler, it writes directly to
// the client and returns only the observed status. It cannot be rewritten.
type Middleware = func(Context, Next) Reply

type step struct {
	native Middleware
	http   Layer
}

// Normalize named function types once, never on a request.
func asStep(fn any) step {
	v := reflect.ValueOf(fn)
	if v.IsValid() && v.Kind() == reflect.Func && !v.IsNil() {
		if t := reflect.TypeFor[Middleware](); v.CanConvert(t) {
			return step{native: v.Convert(t).Interface().(Middleware)}
		}
		if t := reflect.TypeFor[Layer](); v.CanConvert(t) {
			return step{http: v.Convert(t).Interface().(Layer)}
		}
	}
	panic("omniflux: Through expects a non-nil Middleware or HTTP Layer")
}

func compose(layers []step, next Next) Next {
	for i := len(layers) - 1; i >= 0; i-- {
		fn, inner := layers[i].native, next
		next = func(c Context) Reply { return fn(c, inner) }
	}
	return next
}

type endpointHandler struct {
	fields []field
	chain  Endpoint
	shared bool
}

func (h *endpointHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := webContext(r, &h.fields)
	if h.shared {
		c.initValues()
	}
	h.chain(c).write(w)
}

type handlerBuilder func(string, *[]field) http.Handler

func (hit *target) compile(path string, layers []step, endpoint Endpoint, build handlerBuilder) {
	// Keep the direct JSON writer when no native middleware needs a Reply.
	var h http.Handler
	n := len(layers)
	if build != nil && (endpoint == nil || n == 0 || layers[n-1].http != nil) {
		h = build(path, &hit.fields)
	} else {
		for n > 0 && layers[n-1].native != nil {
			n--
		}
		hit.chain = compose(layers[n:], endpoint)
		hit.shared = n < len(layers)
		h = &hit.endpointHandler
	}
	hit.native = endpoint != nil && n == 0
	for n > 0 {
		n--
		if fn := layers[n].http; fn != nil {
			h = fn(h)
		} else {
			end := n + 1
			for n > 0 && layers[n-1].native != nil {
				n--
			}
			h = beforeHTTP(layers[n:end], h, &hit.fields)
		}
	}
	hit.handler = h
}

// Keep streaming, hijacking and flushing available across an HTTP boundary.
// Once the downstream handler takes ownership, never send a second reply.
func beforeHTTP(layers []step, h http.Handler, fields *[]field) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := webContext(r, fields)
		c.initValues()
		called := false
		pass := func(in Context) Reply {
			if called {
				panic("omniflux: HTTP continuation called twice")
			}
			called = true
			t := &trackedWriter{ResponseWriter: w, status: http.StatusOK}
			h.ServeHTTP(t, in.Request.WithContext(in))
			return Empty(t.status)
		}
		// Keep short-circuit replies editable until the HTTP handler runs.
		reply := layers[0].native(c, compose(layers[1:], pass))
		if !called {
			reply.write(w)
		}
	})
}
