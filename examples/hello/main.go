// Command hello serves the same operation over HTTP, Streamable HTTP MCP
// and, with -stdio, a local MCP subprocess transport.
package main

import (
	"context"
	"flag"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	flux "github.com/herlanai/omniflux"
	"github.com/herlanai/omniflux/fluxlog"
	"github.com/herlanai/omniflux/mcpflux"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type input struct {
	Name string `json:"name" jsonschema:"Name of the person to greet"`
}
type output struct {
	Message string `json:"message"`
}

func validate(_ flux.Context, in input) error {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return flux.InvalidInput("name is required")
	}
	return nil
}

func greet(ctx flux.Context, in input) (output, error) {
	ctx.Logger().Info("greet", "transport", ctx.Transport(), "operation", ctx.Operation())
	return output{"Hello, " + strings.TrimSpace(in.Name) + "!"}, nil
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	stdio := flag.Bool("stdio", false, "serve MCP on standard input and output only")
	delay := flag.Duration("drain", 0, "wait after becoming unready")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := fluxlog.New(os.Stderr)
	slog.SetDefault(logger.Slog())
	hello := flux.DefineContext("greet", "Greet someone by name", greet).CheckContext(validate)
	tools := mcpflux.New("omniflux-hello", "0.1.0")
	mcpflux.PublishWith(tools, hello, mcpflux.ToolOptions[output]{
		Title:       "Greet someone",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	})
	if *stdio {
		if err := tools.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			log.Fatal(err)
		}
		return
	}
	srv := flux.NewServer(*addr)
	srv.DrainDelay = *delay
	srv.HTTP.ReadTimeout = 15 * time.Second
	srv.HTTP.WriteTimeout = 30 * time.Second

	api := flux.Scope("/v1",
		flux.ServeJSON("/users/{id}", func(in flux.Context) map[string]string {
			return map[string]string{"id": in.Path("id")}
		}),
		flux.AcceptJSON("/greet", hello),
	).Through(flux.Capacity(256), flux.MaxBody(1<<20))
	agent := mcpflux.Streamable("/agent/mcp", tools, mcpflux.Options{MaxBodyBytes: 1 << 20})
	app := flux.Compile(
		flux.GET("/livez", func(flux.Context) flux.Reply { return flux.Empty(http.StatusOK) }),
		flux.GET("/readyz", srv.Ready),
		api, agent.Through(flux.Capacity(64)),
	)
	slog.Info("listening", "address", *addr)
	if err := srv.ListenAndServe(ctx, flux.Around(app, fluxlog.Access(logger, "/livez", "/readyz"), flux.Recover)); err != nil {
		log.Fatal(err)
	}
}
