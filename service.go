// Package omniflux defines typed operations and compiles HTTP bindings into
// immutable services. A service implements http.Handler and has no start phase.
package omniflux

import (
	"net/http"
	"slices"
	"strings"
)

// Endpoint returns a complete response. Use HTTP for streaming or upgrades.
type Endpoint func(Context) Reply

// Layer is the standard Go HTTP middleware signature.
type Layer = func(http.Handler) http.Handler

// Binding is a reusable description of one or more routes.
type Binding struct {
	install func(*Service, string, []step)
}

// GET binds a GET endpoint. Register HEAD separately when needed.
func GET(path string, endpoint Endpoint) Binding {
	return route(http.MethodGet, path, endpoint)
}

// POST binds a POST endpoint.
func POST(path string, endpoint Endpoint) Binding {
	return route(http.MethodPost, path, endpoint)
}

// PUT binds a PUT endpoint.
func PUT(path string, endpoint Endpoint) Binding {
	return route(http.MethodPut, path, endpoint)
}

// PATCH binds a PATCH endpoint.
func PATCH(path string, endpoint Endpoint) Binding {
	return route(http.MethodPatch, path, endpoint)
}

// DELETE binds a DELETE endpoint.
func DELETE(path string, endpoint Endpoint) Binding {
	return route(http.MethodDelete, path, endpoint)
}

// HEAD binds a HEAD endpoint.
func HEAD(path string, endpoint Endpoint) Binding {
	return route(http.MethodHead, path, endpoint)
}

// OPTIONS binds an OPTIONS endpoint.
func OPTIONS(path string, endpoint Endpoint) Binding {
	return route(http.MethodOptions, path, endpoint)
}

// Route accepts a combined method and path, including custom HTTP methods.
func Route(pattern string, endpoint Endpoint) Binding {
	method, path := splitPattern(pattern)
	return route(method, path, endpoint)
}

func route(method, path string, endpoint Endpoint) Binding {
	if endpoint == nil {
		panic("omniflux: nil endpoint")
	}
	return bind(method, path, endpoint, nil)
}

// HTTP mounts a standard handler. Captures are available via Request.PathValue.
func HTTP(pattern string, handler http.Handler) Binding {
	method, path := splitPattern(pattern)
	return HTTPMethod(method, path, handler)
}

// HTTPMethod mounts a standard handler with a separate method and path.
func HTTPMethod(method, path string, handler http.Handler) Binding {
	if handler == nil {
		panic("omniflux: nil handler")
	}
	return bind(method, path, nil, func(_ string, fields []field) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, f := range fields {
				r.SetPathValue(f.name, f.read(r.URL.Path))
			}
			handler.ServeHTTP(w, r.WithContext(webContext(r, &fields)))
		})
	})
}

func splitPattern(pattern string) (string, string) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		panic("omniflux: expected METHOD /path, got " + pattern)
	}
	return method, path
}

func bind(method, path string, endpoint Endpoint, build func(string, []field) http.Handler) Binding {
	if method == "" || strings.ContainsAny(method, " \t\r\n") {
		panic("omniflux: invalid method " + method)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \t\r\n") {
		panic("omniflux: invalid path " + path)
	}
	return Binding{install: func(s *Service, prefix string, layers []step) {
		full := prefix + path
		fields := parseFields(full)
		h := compileHandler(full, fields, layers, endpoint, build)
		if s.methods[method] == nil {
			s.methods[method] = &index{}
		}
		native := endpoint != nil && !slices.ContainsFunc(layers, func(l step) bool { return l.http != nil })
		s.hasHTTP = s.hasHTTP || !native
		s.methods[method].add(full, &target{pattern: method + " " + full, handler: h, native: native}, fields)
	}}
}

// Scope applies a path prefix to a set of bindings. An empty prefix groups
// bindings without changing their paths.
func Scope(prefix string, children ...Binding) Binding {
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, " \t\n\r")) {
		panic("omniflux: invalid scope " + prefix)
	}
	children = slices.Clone(children)
	return Binding{install: func(s *Service, parent string, layers []step) {
		for _, b := range children {
			if b.install == nil {
				panic("omniflux: empty binding")
			}
			b.install(s, parent+prefix, layers)
		}
	}}
}

// Through wraps a binding with native Middleware and standard HTTP Layer
// functions in declaration order. Pass []Middleware and []Layer directly.
// Invalid signatures panic at registration.
func (b Binding) Through(middleware ...any) Binding {
	layers := make([]step, 0, len(middleware))
	for _, fn := range middleware {
		switch group := fn.(type) {
		case []Layer:
			for _, layer := range group {
				layers = append(layers, asStep(layer))
			}
		case []Middleware:
			for _, layer := range group {
				layers = append(layers, asStep(layer))
			}
		default:
			layers = append(layers, asStep(fn))
		}
	}
	return Binding{install: func(s *Service, prefix string, outer []step) {
		b.install(s, prefix, append(slices.Clip(outer), layers...))
	}}
}

// Around establishes the request trace before entering the first layer.
// It wraps any handler, including a service and its 404 and 405 responses.
func Around(h http.Handler, layers ...Layer) http.Handler {
	for i := len(layers) - 1; i >= 0; i-- {
		h = layers[i](h)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, traceRequest(w, r))
	})
}

// Service is an immutable routing table. Compile another service to change it.
type Service struct {
	get, post *index
	methods   map[string]*index
	fallback  http.Handler
	hasHTTP   bool
}

// Compile checks patterns and builds a service. Conflicts and malformed
// bindings panic at composition time, before the first request arrives.
func Compile(bindings ...Binding) *Service {
	s := &Service{methods: make(map[string]*index)}
	Scope("", bindings...).install(s, "", nil)
	s.get, s.post = s.methods[http.MethodGet], s.methods[http.MethodPost]
	return s
}

// WithFallback returns a copy that delegates unknown paths to h.
// Requests to a known path with an unsupported method still return 405.
func (s *Service) WithFallback(h http.Handler) *Service {
	clone := *s
	clone.fallback = h
	return &clone
}

// NativeOnly reports whether every route uses synchronous native endpoints
// and middleware. Buffered transports cannot run arbitrary HTTP handlers.
func (s *Service) NativeOnly() bool {
	return !s.hasHTTP && s.fallback == nil
}

// NativeHandler returns the matched synchronous handler, or nil for HTTP
// layers, HTTP handlers and misses. Transports must supply the decoded URL.Path
// and invoke the result only for the same method and path.
func (s *Service) NativeHandler(method, path string) http.Handler {
	if routes := s.methods[method]; routes != nil {
		if hit := routes.find(path); hit != nil && hit.native {
			return hit
		}
	}
	return nil
}

func (hit *target) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Pattern = hit.pattern
	hit.serve(w, r)
}

// ServeHTTP matches the decoded URL.Path without redirects or path cleaning.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var routes *index
	switch r.Method {
	case http.MethodGet:
		routes = s.get
	case http.MethodPost:
		routes = s.post
	default:
		routes = s.methods[r.Method]
	}
	if routes != nil {
		if hit := routes.find(r.URL.Path); hit != nil {
			hit.ServeHTTP(w, r)
			return
		}
	}
	s.miss(w, traceRequest(w, r))
}

func (s *Service) miss(w http.ResponseWriter, r *http.Request) {
	var allowed []string
	for method, routes := range s.methods {
		if method != r.Method && routes.find(r.URL.Path) != nil {
			allowed = append(allowed, method)
		}
	}
	if len(allowed) > 0 {
		slices.Sort(allowed)
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	} else if s.fallback != nil {
		s.fallback.ServeHTTP(w, r)
	} else {
		http.NotFound(w, r)
	}
}
