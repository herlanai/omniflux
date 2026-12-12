package benchmarks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
)

// BenchmarkChatPOST includes client, TCP, HTTP parsing, JSON decode and encode,
// and full response validation. Neither server performs a model request.
func BenchmarkChatPOST(b *testing.B) { chatPOST(b, false) }

// BenchmarkChatDedicated gives each worker its own HTTP connection pool.
// This removes contention on the shared client transport's idle list.
func BenchmarkChatDedicated(b *testing.B) { chatPOST(b, true) }

func chatPOST(b *testing.B, dedicated bool) {
	wire, err := json.Marshal(conversationFixture())
	if err != nil {
		b.Fatal(err)
	}
	echo := flux.Define("echo", "Echo a conversation", func(_ context.Context, in chat) (chat, error) { return in, nil })
	app := flux.Compile(flux.AcceptJSON("/chat", echo).Through(flux.MaxBody(1 << 20)))
	g := gin.New()
	g.POST("/chat", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		var in chat
		if err := c.ShouldBindJSON(&in); err != nil {
			c.Status(400)
			return
		}
		c.JSON(200, in)
	})
	for _, tc := range []struct {
		name    string
		handler http.Handler
	}{{"OmniFlux", app}, {"Gin", g}} {
		b.Run(tc.name, func(b *testing.B) {
			server := serveLoopback(b, tc.handler)
			defer server.Close()
			shared := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 128}, Timeout: 3 * time.Second}
			defer shared.CloseIdleConnections()
			url := server.URL + "/chat"
			var failed atomic.Int64
			b.SetParallelism(8)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				client := shared
				if dedicated {
					client = &http.Client{Transport: &http.Transport{MaxConnsPerHost: 1}, Timeout: 3 * time.Second}
					defer client.CloseIdleConnections()
				}
				for pb.Next() {
					res, err := client.Post(url, "application/json", bytes.NewReader(wire))
					if err != nil {
						failed.Add(1)
						continue
					}
					body, err := io.ReadAll(res.Body)
					res.Body.Close()
					if err != nil || res.StatusCode != 200 || !bytes.Equal(body, wire) {
						failed.Add(1)
					}
				}
			})
			b.StopTimer()
			if failed.Load() != 0 {
				b.Fatalf("%d failed requests", failed.Load())
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
			b.ReportMetric(float64(len(wire)), "payload-B")
		})
	}
}

// BenchmarkChatHandler isolates the handler from sockets and client overhead.
// Each iteration gets a fresh body cursor over identical, immutable JSON.
func BenchmarkChatHandler(b *testing.B) {
	wire, err := json.Marshal(conversationFixture())
	if err != nil {
		b.Fatal(err)
	}
	echo := flux.Define("echo", "Echo a conversation", func(_ context.Context, in chat) (chat, error) { return in, nil })
	app := flux.Compile(flux.AcceptJSON("/chat", echo).Through(flux.MaxBody(1 << 20)))
	r := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(wire))
	r.Header.Set("Content-Type", "application/json")
	w := &sink{header: make(http.Header)}
	reader := bytes.NewReader(wire)
	body := io.NopCloser(reader)
	app.ServeHTTP(w, r)
	if w.code != 200 {
		b.Fatal(w.code)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		reader.Reset(wire)
		r.Body = body
		clear(w.header)
		w.code = 0
		app.ServeHTTP(w, r)
		if w.code != 200 {
			b.Fatal(w.code)
		}
	}
}
