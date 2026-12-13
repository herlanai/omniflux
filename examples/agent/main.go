// Command agent demonstrates discovery and one deterministic tool call.
// It does not require a model API key or send data to a hosted model.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/herlanai/omnison"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	endpoint := flag.String("endpoint", "http://127.0.0.1:8080/agent/mcp", "MCP endpoint")
	name := flag.String("name", "Ada", "name to send to the greet tool")
	flag.Parse()
	if err := run(*endpoint, *name, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func run(endpoint, name string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "omniflux-agent", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return err
	}
	defer session.Close()
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return err
		}
		if tool.Name != "greet" {
			continue
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: map[string]string{"name": name}})
		if err != nil {
			return err
		}
		if result.IsError {
			return fmt.Errorf("greet returned a tool error: %v", result.Content)
		}
		return omnison.NewLineEncoder(out).Encode(result.StructuredContent)
	}
	return fmt.Errorf("server does not advertise greet")
}
