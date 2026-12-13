package benchmarks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	flux "github.com/herlanai/omniflux"
)

// BenchmarkChatPOST includes client, TCP, HTTP parsing, JSON decode and encode,
// and full response validation. Neither server performs a model request.
func BenchmarkChatPOST(b *testing.B) { chatPOST(b, false, conversationFixture()) }

// BenchmarkChatDedicated gives each worker its own HTTP connection pool.
// This removes contention on the shared client transport's idle list.
func BenchmarkChatDedicated(b *testing.B) { chatPOST(b, true, conversationFixture()) }

func chatHandlers() []subject {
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
	return []subject{{"OmniFlux", app}, {"Gin", g}}
}

// Longer, distinct messages exercise buffers above the small JSON pool limit.
func longConversation() chat {
	in := conversationFixture()
	for i := range in.Messages {
		m := &in.Messages[i]
		if i%2 == 1 {
			m.Role = "assistant"
		}
		m.Content = fmt.Sprintf("Turn %d. ", i) + strings.Repeat(m.Content+" ", 44)
	}
	return in
}

func BenchmarkLongChatDedicated(b *testing.B) { chatPOST(b, true, longConversation()) }

func chatPOST(b *testing.B, dedicated bool, input chat) {
	wire, err := json.Marshal(input)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range chatHandlers() {
		b.Run(tc.name, func(b *testing.B) {
			server := serveLoopback(b, tc.h)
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
	benchmarkChatHandler(b, conversationFixture())
}

func BenchmarkLongChatHandler(b *testing.B) { benchmarkChatHandler(b, longConversation()) }

func benchmarkChatHandler(b *testing.B, input chat) {
	wire, err := json.Marshal(input)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range chatHandlers() {
		b.Run(tc.name, func(b *testing.B) {
			chatHandler(b, tc.h, wire)
		})
	}
}

func chatHandler(b *testing.B, app http.Handler, wire []byte) {
	r := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(wire))
	r.Header.Set("Content-Type", "application/json")
	w := &sink{header: make(http.Header)}
	reader := bytes.NewReader(wire)
	body := io.NopCloser(reader)
	check := httptest.NewRecorder()
	app.ServeHTTP(check, r)
	if check.Code != 200 || !bytes.Equal(check.Body.Bytes(), wire) {
		b.Fatal("invalid chat response", check.Code)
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
