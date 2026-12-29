package benchmarks

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
)

func init() { gin.SetMode(gin.ReleaseMode) }

type subject struct {
	name string
	h    http.Handler
}

// Both routers serve the same 202 routes without default middleware.
func routers() []subject {
	return makeRouters(true)
}

// Keep bare Gin as the primary comparison. GinTrace adds the same trace
// policy using the public HTTP adapter to isolate the cost of tracing.
func tracedRouters() []subject {
	pair := routers()
	return append(pair, subject{"GinTrace", flux.Around(pair[1].h)})
}

func makeRouters(direct bool) []subject {
	var routes []flux.Binding
	g := gin.New()
	for i := 0; i < 100; i++ {
		base := fmt.Sprintf("/v1/services/%d", i)
		routes = append(routes, flux.GET(base, func(flux.Context) flux.Reply { return flux.Empty(204) }))
		g.GET(base, func(c *gin.Context) { c.Status(204) })
		routes = append(routes, flux.GET(base+"/users/{id}", func(in flux.Context) flux.Reply {
			if in.Path("id") == "42" {
				return flux.Empty(204)
			}
			return flux.Empty(400)
		}))
		g.GET(base+"/users/:id", func(c *gin.Context) {
			if c.Param("id") == "42" {
				c.Status(204)
			}
		})
	}
	if direct {
		routes = append(routes, flux.ServeJSON("/json/{id}", func(in flux.Context) payload { return payload{in.Path("id")} }))
	} else {
		routes = append(routes, flux.GET("/json/{id}", func(in flux.Context) flux.Reply { return flux.JSON(200, payload{in.Path("id")}) }))
	}
	g.GET("/json/:id", func(c *gin.Context) { c.JSON(200, payload{c.Param("id")}) })
	routes = append(routes, flux.GET("/teams/{team}/members/{id}", func(in flux.Context) flux.Reply {
		if in.Path("team") == "red" && in.Path("id") == "42" {
			return flux.Empty(204)
		}
		return flux.Empty(400)
	}))
	g.GET("/teams/:team/members/:id", func(c *gin.Context) {
		if c.Param("team") == "red" && c.Param("id") == "42" {
			c.Status(204)
		}
	})
	return []subject{{"OmniFlux", flux.Compile(routes...)}, {"Gin", g}}
}

type payload struct {
	ID string `json:"id"`
}

type sink struct {
	header http.Header
	code   int
}

func (w *sink) Header() http.Header         { return w.header }
func (w *sink) WriteHeader(code int)        { w.code = code }
func (w *sink) Write(p []byte) (int, error) { return len(p), nil }

func BenchmarkRouter(b *testing.B) {
	for _, tc := range []struct {
		name, path string
		code       int
	}{
		{"Static", "/v1/services/73", 204},
		{"Param", "/v1/services/73/users/42", 204},
		{"Multi", "/teams/red/members/42", 204},
		{"JSON", "/json/42", 200},
	} {
		// Keep both defaults and both controls. Do not use the untraced
		// service for the ordinary HTTP or pipeline comparisons.
		subjects := tracedRouters()
		app := subjects[0].h.(*flux.Service)
		subjects = append(subjects, subject{"OmniFluxNoTrace", app.WithoutHTTPTrace()})
		for _, router := range subjects {
			b.Run(tc.name+"/"+router.name, func(b *testing.B) {
				req := httptest.NewRequest("GET", tc.path, nil)
				w := &sink{header: make(http.Header)}
				router.h.ServeHTTP(w, req)
				if w.code != tc.code {
					b.Fatal(w.code)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					clear(w.header)
					w.code = 0
					router.h.ServeHTTP(w, req)
				}
			})
		}
	}
}

// BenchmarkLoopback includes TCP, HTTP/1.1 keep-alive, JSON and a concurrent client.
func BenchmarkLoopback(b *testing.B) {
	for _, factor := range []int{1, 8} {
		for _, router := range routers() {
			b.Run(fmt.Sprintf("%dClients/%s", factor*runtime.GOMAXPROCS(0), router.name), func(b *testing.B) {
				s := serveLoopback(b, router.h)
				defer s.Close()
				transport := &http.Transport{MaxIdleConnsPerHost: 128}
				defer transport.CloseIdleConnections()
				client := &http.Client{Transport: transport}
				var failed atomic.Int64
				b.SetParallelism(factor)
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						res, err := client.Get(s.URL + "/json/42")
						if err != nil {
							failed.Add(1)
							continue
						}
						data, err := io.ReadAll(res.Body)
						res.Body.Close()
						if err != nil || res.StatusCode != 200 || string(data) != `{"id":"42"}` {
							failed.Add(1)
						}
					}
				})
				b.StopTimer()
				if failed.Load() > 0 {
					b.Fatalf("%d failed requests", failed.Load())
				}
				b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
			})
		}
	}
}

// BenchmarkNativeMiddleware isolates the incremental cost of a matched route,
// a pass-through middleware, and an identity shared with the endpoint.
func BenchmarkNativeMiddleware(b *testing.B) {
	plain := flux.GET("/user/{id}", func(c flux.Context) flux.Reply {
		if c.Path("id") != "42" {
			return flux.Empty(400)
		}
		return flux.Empty(204)
	})
	pass := func(c flux.Context, next flux.Next) flux.Reply { return next(c) }
	shared := flux.GET("/user/{id}", func(c flux.Context) flux.Reply {
		if c.Get("user") != "42" {
			return flux.Empty(400)
		}
		return flux.Empty(204)
	}).Through(func(c flux.Context, next flux.Next) flux.Reply {
		c.Set("user", c.Path("id"))
		return next(c)
	})
	for _, tc := range []subject{
		{"Plain", flux.Compile(plain)},
		{"Pass", flux.Compile(plain.Through(pass))},
		{"SetGet", flux.Compile(shared)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest("GET", "/user/42", nil)
			w := &sink{header: make(http.Header)}
			tc.h.ServeHTTP(w, req)
			if w.code != 204 {
				b.Fatal(w.code)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tc.h.ServeHTTP(w, req)
			}
		})
	}
}
