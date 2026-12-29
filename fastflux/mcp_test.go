package fastflux_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fastflux"
	"github.com/herlanai/omniflux/mcpflux"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCP(t *testing.T) {
	type echo struct {
		Text string `json:"text"`
	}
	for _, mode := range []fastflux.Mode{fastflux.Auto, fastflux.FastHTTP} {
		for _, stateful := range []bool{false, true} {
			t.Run(fmt.Sprintf("mode-%d/stateful-%t", mode, stateful), func(t *testing.T) {
				s := mcpflux.New("test", "1")
				mcpflux.Publish(s, flux.DefineContext("echo", "Echo text", func(c flux.Context, in echo) (echo, error) {
					if c.TraceID() == "" || c.Transport() != flux.MCP {
						t.Error("missing MCP metadata")
					}
					return in, nil
				}))
				app := flux.Compile(mcpflux.Streamable("/mcp", s, mcpflux.Options{Stateful: stateful}))
				base := startMode(t, mode, app)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				// An overlapping SDK request can reuse a connection while a
				// second dial completes. Close this test's unused connections
				// after the session DELETE and before draining the server.
				httpClient := &http.Client{Transport: &http.Transport{}}
				defer httpClient.CloseIdleConnections()
				client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
				session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
					Endpoint:             base + "/mcp",
					HTTPClient:           httpClient,
					DisableStandaloneSSE: true,
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := session.Close(); err != nil {
						t.Error(err)
					}
				}()
				tools, err := session.ListTools(ctx, nil)
				if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "echo" {
					t.Fatal(tools, err)
				}
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: echo{"hello"}})
				if err != nil || result.IsError || !strings.Contains(fmt.Sprint(result.StructuredContent), "hello") {
					t.Fatal(result, err)
				}
			})
		}
	}
}
