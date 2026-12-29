package benchmarks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
)

// BenchmarkJSONResponse varies output size independently of request size.
// The response must be encoded on every call, including for large GETs.
func BenchmarkJSONResponse(b *testing.B) {
	type result struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	for _, n := range []int{16, 4096, 131072} {
		text := strings.Repeat("a", n)
		want, err := json.Marshal(result{"42", text})
		if err != nil {
			b.Fatal(err)
		}
		app := flux.Compile(flux.ServeJSON("/items/{id}", func(c flux.Context) result {
			return result{c.Path("id"), text}
		}))
		g := gin.New()
		g.GET("/items/:id", func(c *gin.Context) { c.JSON(200, result{c.Param("id"), text}) })
		for _, r := range []subject{{"OmniFlux", app}, {"Gin", g}} {
			b.Run(fmt.Sprintf("%d/%s", n, r.name), func(b *testing.B) {
				req := httptest.NewRequest(http.MethodGet, "/items/42", nil)
				check := httptest.NewRecorder()
				r.h.ServeHTTP(check, req)
				if check.Code != http.StatusOK || check.Body.String() != string(want) {
					b.Fatal("invalid JSON response")
				}
				w := &sink{header: make(http.Header)}
				b.ReportAllocs()
				for b.Loop() {
					clear(w.header)
					w.code = 0
					r.h.ServeHTTP(w, req)
					if w.code != http.StatusOK {
						b.Fatal(w.code)
					}
				}
			})
		}
	}
}

func BenchmarkRejectedInput(b *testing.B) {
	op := flux.DefineContext("validate", "Require a name", func(_ flux.Context, name string) (string, error) {
		if name == "" {
			return "", flux.InvalidInput("name is required")
		}
		return name, nil
	})
	app := flux.Compile(flux.AcceptJSON("/", op))
	for _, tc := range []struct{ name, raw, want string }{
		{"Malformed", `"bad`, `{"error":"invalid JSON input"}`},
		{"Null", "null", `{"error":"invalid JSON input"}`},
		{"Invalid", `""`, `{"error":"name is required"}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			data := []byte(tc.raw)
			r := bytes.NewReader(data)
			body := io.NopCloser(r)
			req := httptest.NewRequest("POST", "/", r)
			check := httptest.NewRecorder()
			app.ServeHTTP(check, req)
			if check.Code != http.StatusBadRequest || check.Body.String() != tc.want {
				b.Fatal(check.Code, check.Body.String())
			}
			w := &sink{header: make(http.Header)}
			b.ReportAllocs()
			for b.Loop() {
				r.Reset(data)
				req.Body = body
				clear(w.header)
				w.code = 0
				app.ServeHTTP(w, req)
				if w.code != http.StatusBadRequest {
					b.Fatal(w.code)
				}
			}
		})
	}
}
