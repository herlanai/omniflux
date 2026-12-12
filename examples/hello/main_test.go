package main

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Start the real example in a child process with stdout reserved for MCP.
func TestMain(m *testing.M) {
	if os.Getenv("OMNIFLUX_TEST_STDIO") == "1" {
		os.Args = []string{os.Args[0], "-stdio"}
		main()
		return
	}
	os.Exit(m.Run())
}

func TestStdio(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), "OMNIFLUX_TEST_STDIO=1")
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "greet", Arguments: input{Name: "Ada"}})
	if err != nil || res.IsError || len(res.Content) == 0 {
		t.Fatalf("%v %v", res, err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || text.Text != `{"message":"Hello, Ada!"}` {
		t.Fatalf("%v", text)
	}
}
