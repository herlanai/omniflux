package benchmarks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
)

// Include both creating the bindings and compiling the table. Only path
// string formatting is outside timing for each router.
func BenchmarkRegister(b *testing.B) {
	var paths [100]struct{ base, flux, gin string }
	for i := range paths {
		p := &paths[i]
		p.base = fmt.Sprintf("/v1/services/%d", i)
		p.flux, p.gin = p.base+"/users/{id}", p.base+"/users/:id"
	}
	b.Run("OmniFlux", func(b *testing.B) {
		fn := func(flux.Context) flux.Reply { return flux.Empty(204) }
		b.ReportAllocs()
		for b.Loop() {
			routes := make([]flux.Binding, 0, 2*len(paths))
			for _, p := range paths {
				routes = append(routes, flux.GET(p.base, fn), flux.GET(p.flux, fn))
			}
			flux.Compile(routes...)
		}
	})
	b.Run("Gin", func(b *testing.B) {
		fn := func(c *gin.Context) { c.Status(204) }
		b.ReportAllocs()
		for b.Loop() {
			g := gin.New()
			for _, p := range paths {
				g.GET(p.base, fn)
				g.GET(p.gin, fn)
			}
		}
	})
}

// Measure each framework's built-in errors. Enable Gin's optional 405
// handling so the two routers agree on the status and allowed method.
func BenchmarkMiss(b *testing.B) {
	subjects := routers()
	subjects[1].h.(*gin.Engine).HandleMethodNotAllowed = true
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/v1/absent", 404},
		{"POST", "/v1/services/73/users/42", 405},
	} {
		for _, r := range subjects {
			b.Run(fmt.Sprintf("%d/%s", tc.code, r.name), func(b *testing.B) {
				req := httptest.NewRequest(tc.method, tc.path, nil)
				w := &sink{header: make(http.Header)}
				r.h.ServeHTTP(w, req)
				if w.code != tc.code || tc.code == 405 && w.header.Get("Allow") != "GET" {
					b.Fatal(w.code, w.header)
				}
				b.ReportAllocs()
				for b.Loop() {
					clear(w.header)
					w.code = 0
					r.h.ServeHTTP(w, req)
				}
			})
		}
	}
}
