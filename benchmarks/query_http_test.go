package benchmarks

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
)

// BenchmarkQueryHTTP measures the last key over real TCP on net/http.
// Both sides include HTTP parsing, dynamic JSON, a client per worker and
// response validation. This also exercises queries above 4 KiB.
func BenchmarkQueryHTTP(b *testing.B) {
	for _, n := range []int{4, 128, 256, 512} {
		pairs := make([]string, n)
		for i := range pairs {
			pairs[i] = fmt.Sprintf("f%d=v%d", i, i)
		}
		key := fmt.Sprintf("f%d", n-1)
		want := fmt.Sprintf(`{"id":"v%d"}`, n-1)
		app := flux.Compile(flux.ServeJSON("/search", func(c flux.Context) payload {
			return payload{c.Query(key)}
		}))
		g := gin.New()
		g.GET("/search", func(c *gin.Context) { c.JSON(200, payload{c.Query(key)}) })
		for _, r := range []subject{{"OmniFlux", app}, {"Gin", g}} {
			b.Run(fmt.Sprintf("%d/%s", n, r.name), func(b *testing.B) {
				server := serveLoopback(b, r.h)
				defer server.Close()
				url := server.URL + "/search?" + strings.Join(pairs, "&")
				b.SetParallelism(8)
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					client := &http.Client{Transport: &http.Transport{MaxConnsPerHost: 1}, Timeout: 3 * time.Second}
					defer client.CloseIdleConnections()
					for pb.Next() {
						res, err := client.Get(url)
						if err != nil {
							b.Error(err)
							return
						}
						data, err := io.ReadAll(res.Body)
						res.Body.Close()
						if err != nil || res.StatusCode != http.StatusOK || string(data) != want {
							b.Errorf("status %d, body %q, error %v", res.StatusCode, data, err)
							return
						}
					}
				})
				b.StopTimer()
				b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
			})
		}
	}
}
