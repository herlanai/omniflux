package mcpflux_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/mcpflux"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type lookupResult struct {
	Name    string   `json:"name"`
	Matches []string `json:"matches"`
}

type countedTransport struct {
	http.RoundTripper
	bytes atomic.Int64
}

type countedBody struct {
	io.ReadCloser
	bytes *atomic.Int64
}

func (b countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.bytes.Add(int64(n))
	return n, err
}

func (t *countedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(r)
	if err == nil {
		res.Body = countedBody{res.Body, &t.bytes}
	}
	return res, err
}

// BenchmarkAgent times a checked local call or a full SDK tools/call with a
// warm session. Initialization, discovery and the fixture are outside timing.
func BenchmarkAgent(b *testing.B) {
	var docs []string
	for i := range 64 {
		docs = append(docs, fmt.Sprintf("doc-%02d %s", i, strings.Repeat("Deployment guide and example. ", 8)))
	}
	op := flux.DefineContext("lookup", "Find documentation", func(c flux.Context, a args) (lookupResult, error) {
		if c.TraceID() == "" || c.Operation() != "lookup" {
			return lookupResult{}, fmt.Errorf("missing call metadata")
		}
		return lookupResult{Name: a.Name, Matches: docs}, nil
	}).CheckContext(func(c flux.Context, a args) error {
		if a.Name == "" {
			return flux.InvalidInput("missing name")
		}
		return nil
	})
	b.Run("Local", func(b *testing.B) {
		ctx := context.Background()
		b.ReportAllocs()
		for b.Loop() {
			out, err := op.Call(ctx, args{"agent"})
			if err != nil || out.Name != "agent" || len(out.Matches) != len(docs) {
				b.Fatal(err)
			}
		}
	})
	for _, mode := range []string{"SSE", "JSON", "Summary"} {
		b.Run(mode, func(b *testing.B) {
			s := mcpflux.New("bench", "1")
			if mode == "Summary" {
				mcpflux.PublishWith(s, op, mcpflux.ToolOptions[lookupResult]{
					Text: func(out lookupResult) string { return fmt.Sprintf("%d matches", len(out.Matches)) },
				})
			} else {
				mcpflux.Publish(s, op)
			}
			app := flux.Compile(mcpflux.Streamable("/mcp", s, mcpflux.Options{JSONResponse: mode != "SSE"}))
			server := httptest.NewServer(app)
			defer server.Close()
			tr := &countedTransport{RoundTripper: &http.Transport{DisableCompression: true}}
			client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
			defer client.CloseIdleConnections()
			ctx := b.Context()
			agent := mcp.NewClient(&mcp.Implementation{Name: "bench", Version: "1"}, nil)
			session, err := agent.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
			if err != nil {
				b.Fatal(err)
			}
			defer session.Close()
			list, err := session.ListTools(ctx, nil)
			if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != "lookup" {
				b.Fatal("discovery", err)
			}
			call := func() {
				res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "lookup", Arguments: args{"agent"}})
				if err != nil || res.IsError || len(res.Content) != 1 {
					b.Fatal("call", err)
				}
				if mode == "Summary" && res.Content[0].(*mcp.TextContent).Text != "64 matches" {
					b.Fatal("missing summary")
				}
				obj, ok := res.StructuredContent.(map[string]any)
				items, _ := obj["matches"].([]any)
				if !ok || obj["name"] != "agent" || len(items) != len(docs) {
					b.Fatal("wrong result")
				}
				for i, item := range items {
					if item != docs[i] {
						b.Fatal("incorrect document", i)
					}
				}
			}
			call()
			tr.bytes.Store(0)
			b.ReportAllocs()
			for b.Loop() {
				call()
			}
			b.ReportMetric(float64(tr.bytes.Load())/float64(b.N), "response-B/op")
		})
	}
}
