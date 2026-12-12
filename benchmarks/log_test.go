package benchmarks

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fluxlog"
)

// BenchmarkAccess measures the entire routing and logging path. Each request
// produces a record. Discard isolates processing, DevNull includes a write.
func BenchmarkAccess(b *testing.B) {
	file, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer file.Close()
	for _, dest := range []struct {
		name string
		out  io.Writer
	}{
		{"Discard", io.Discard}, {"DevNull", file}, {"Buffered", fluxlog.NewBuffer(file, 64<<10)},
	} {
		app := flux.Compile(flux.Route("GET /users/{id}", func(flux.Context) flux.Reply { return flux.Empty(204) }))
		g := gin.New()
		g.Use(gin.LoggerWithWriter(dest.out))
		g.GET("/users/:id", func(c *gin.Context) { c.Status(204) })
		for _, tc := range []struct {
			name string
			h    http.Handler
		}{
			{"Fluxlog", fluxlog.Access(fluxlog.New(dest.out))(app)},
			{"Slog", flux.AccessLog(slog.New(slog.NewJSONHandler(dest.out, nil)))(app)},
			{"Gin", g},
		} {
			b.Run(dest.name+"/"+tc.name, func(b *testing.B) {
				b.ReportAllocs()
				b.RunParallel(func(pb *testing.PB) {
					r := httptest.NewRequest("GET", "/users/42", nil)
					w := &sink{header: make(http.Header)}
					for pb.Next() {
						w.code = 0
						tc.h.ServeHTTP(w, r)
						if w.code != 204 {
							b.Errorf("status %d", w.code)
							return
						}
					}
				})
				if buf, ok := dest.out.(*fluxlog.Buffer); ok {
					if err := buf.Flush(); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
