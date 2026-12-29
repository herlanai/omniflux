package benchmarks

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
)

// BenchmarkQuery includes dispatch and a single lookup per request. Both
// handlers use their framework's first-value API. Vary the key position so
// the benefit of stopping at the first match is visible separately.
func BenchmarkQuery(b *testing.B) {
	for _, n := range []int{4, 32, 128, 256, 512} {
		pairs := make([]string, n)
		for i := range pairs {
			pairs[i] = fmt.Sprintf("f%d=v%d", i, i)
		}
		path := "/search?" + strings.Join(pairs, "&")
		for _, pos := range []struct {
			name string
			idx  int
		}{{"First", 0}, {"Last", n - 1}, {"Miss", n}} {
			key := fmt.Sprintf("f%d", pos.idx)
			want := ""
			if pos.idx < n {
				want = fmt.Sprintf("v%d", pos.idx)
			}
			status := func(value string) int {
				if value == want {
					return http.StatusNoContent
				}
				return http.StatusBadRequest
			}
			app := flux.Compile(flux.GET("/search", func(c flux.Context) flux.Reply {
				return flux.Empty(status(c.Query(key)))
			}))
			g := gin.New()
			g.GET("/search", func(c *gin.Context) { c.Status(status(c.Query(key))) })
			for _, router := range []subject{{"OmniFlux", app}, {"Gin", g}} {
				b.Run(fmt.Sprintf("%d/%s/%s", n, pos.name, router.name), func(b *testing.B) {
					req := httptest.NewRequest(http.MethodGet, path, nil)
					w := &sink{header: make(http.Header)}
					b.ReportAllocs()
					for b.Loop() {
						clear(w.header)
						w.code = 0
						router.h.ServeHTTP(w, req)
						if w.code != http.StatusNoContent {
							b.Fatalf("lookup %q returned status %d", key, w.code)
						}
					}
				})
			}
		}
	}
}
