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
	install func(*Service, string, []Layer)
}

// Route binds an endpoint to a method and path, e.g. "GET /books/{id}".
func Route(pattern string, endpoint Endpoint) Binding {
	if endpoint == nil {
		panic("omniflux: nil endpoint")
	}
	return bind(pattern, func(_ string, fields []field) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			endpoint(webContext(r, &fields)).write(w)
		})
	})
}

// HTTP mounts a standard handler. Captures are available via Request.PathValue.
func HTTP(pattern string, handler http.Handler) Binding {
	if handler == nil {
		panic("omniflux: nil handler")
	}
	return bind(pattern, func(_ string, fields []field) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, f := range fields {
				r.SetPathValue(f.name, f.read(r.URL.Path))
			}
			handler.ServeHTTP(w, r.WithContext(webContext(r, &fields)))
		})
	})
}

func bind(pattern string, build func(string, []field) http.Handler) Binding {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok || method == "" || !strings.HasPrefix(path, "/") || strings.ContainsAny(pattern, "\t\r\n") || strings.Contains(path, " ") {
		panic("omniflux: expected METHOD /path, got " + pattern)
	}
	return Binding{install: func(s *Service, prefix string, layers []Layer) {
		full := prefix + path
		fields := parseFields(full)
		h := Around(build(full, fields), layers...)
		if s.methods[method] == nil {
			s.methods[method] = &index{}
		}
		s.methods[method].add(full, &target{pattern: method + " " + full, handler: h}, fields)
	}}
}

// Scope applies a path prefix to a set of bindings. An empty prefix groups
// bindings without changing their paths.
func Scope(prefix string, children ...Binding) Binding {
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, " \t\n\r")) {
		panic("omniflux: invalid scope " + prefix)
	}
	children = slices.Clone(children)
	return Binding{install: func(s *Service, parent string, layers []Layer) {
		for _, b := range children {
			if b.install == nil {
				panic("omniflux: empty binding")
			}
			b.install(s, parent+prefix, layers)
		}
	}}
}

// Through returns a new binding. The first layer is the outermost wrapper.
// Layers are built per route at compile time. Put shared state in the layer factory.
func (b Binding) Through(layers ...Layer) Binding {
	layers = slices.Clone(layers)
	return Binding{install: func(s *Service, prefix string, outer []Layer) {
		b.install(s, prefix, append(slices.Clip(outer), layers...))
	}}
}

// Around wraps any handler, including a service and its 404 and 405 responses.
func Around(h http.Handler, layers ...Layer) http.Handler {
	for i := len(layers) - 1; i >= 0; i-- {
		h = layers[i](h)
	}
	return h
}

// Service is an immutable routing table. Compile another service to change it.
type Service struct {
	get, post *index
	methods   map[string]*index
	fallback  http.Handler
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
			r.Pattern = hit.pattern
			hit.handler.ServeHTTP(w, r)
			return
		}
	}
	s.miss(w, r)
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
