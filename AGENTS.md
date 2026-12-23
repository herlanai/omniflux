# OmniFlux agent guide

OmniFlux lets you define a typed operation once and call it locally, expose it through HTTP, or publish it as a Model Context Protocol (MCP) tool. The package name is `omniflux`. Follow the examples and import it as `flux`.

Start with the [README](README.md) for integration examples. Before deploying, review the [architecture and deployment guide (Chinese)](docs/architecture.md).

## Add an operation

Define the input, output, and validation rules first. Then choose how callers will reach the operation.

Save this example as `main.go` outside the repository and run `go run /path/to/main.go` from the repository root. It calls the operation locally, then exercises the HTTP route with `httptest` without opening a port.

```go
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"

	flux "github.com/herlanai/omniflux"
)

type input struct {
	Name string `json:"name"`
}

type output struct {
	Message string `json:"message"`
}

func greet(_ flux.Context, in input) (output, error) {
	return output{Message: "Hello, " + strings.TrimSpace(in.Name) + "!"}, nil
}

func validate(_ flux.Context, in input) error {
	if strings.TrimSpace(in.Name) == "" {
		return flux.InvalidInput("name is required")
	}
	return nil
}

func main() {
	op := flux.DefineContext("greet", "Greet someone by name", greet).CheckContext(validate)
	out, err := op.Call(context.Background(), input{Name: "Ada"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(out.Message)

	app := flux.Compile(flux.AcceptJSON("/v1/greet", op))
	req := httptest.NewRequest(http.MethodPost, "/v1/greet", strings.NewReader(`{"name":"Ada"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	fmt.Println(w.Code, w.Body.String())
}
```

The program prints `Hello, Ada!` followed by `200 {"message":"Hello, Ada!"}`. To test the HTTP 400 response, change the request body to `{"name":""}`.

- **Validation.** `CheckContext` returns a new operation. Use that value for local, HTTP, and MCP calls so they share the same checks. Outside HTTP handlers, `c.Request` may be nil.
- **Errors.** Use `Call` for trusted local callers that need the original error. Use `Invoke` when writing a remote adapter. Only put messages safe for clients in `flux.InvalidInput`.
- **HTTP.** `AcceptJSON` binds a POST route and rejects unknown fields, top-level `null`, and trailing data. For a JSON GET route, use `flux.ServeJSON("/users/{id}", fn)` and read the ID with `c.Path("id")`. For custom status codes or headers, use `flux.GET` or `flux.Route` with a handler that returns `flux.Reply`.
- **MCP.** Create a server with `mcpflux.New` and publish each tool explicitly with `mcpflux.Publish(tools, op)`. Registering an HTTP route does not publish a tool. The [hello example](examples/hello/main.go) supports both Streamable HTTP and stdio.

## Choose a server

Start with `srv := flux.NewServer(addr)` and run it with `srv.ListenAndServe(ctx, app)`. To use FastFlux, import the separate `github.com/herlanai/omniflux/fastflux` module, create `srv := fastflux.NewServer(addr)`, and set `srv.Mode` before startup. Both servers accept the same `app`.

| Requirement | Server or mode |
| --- | --- |
| Standard HTTP handlers, streaming uploads, cancellation on disconnect, or HTTP/2 | Use the default Flux server or `fastflux.Standard`. HTTP/2 also requires protocol or TLS configuration. |
| Automatic engine selection | `fastflux.Auto` is the FastFlux default. It selects fasthttp only for a native-only `*flux.Service` on a plain TCP listener with default HTTP settings. |
| Native routes and standard handlers on the same plain TCP listener over HTTP/1.1 | Set `fastflux.FastHTTP` and keep the default HTTP settings. Native routes run synchronously. Standard handlers run through an adapter. |

Auto selects one engine for the entire listener at startup. Adding a `flux.HTTP` binding, an MCP endpoint, `WithFallback`, `flux.Around`, or standard HTTP middleware such as `flux.MaxBody` or `flux.Capacity` selects `net/http`. The low-level constructor `fastflux.New(app)` accepts only native services.

fasthttp buffers the entire request body before routing. The default limit is 1 MiB. Adjust it with `srv.MaxRequestBodySize`. A client disconnect may not cancel the request context immediately. See the [FastFlux guide](fastflux/README.md) for details.

## Find the code to change

| Area | Files and conventions |
| --- | --- |
| Operations and context | [operation.go](operation.go), [context.go](context.go), and [trace.go](trace.go) handle validation, request-scoped values, and tracing. Use `flux.Context` for logic shared across transports. |
| Routing | [service.go](service.go) composes bindings. [index.go](index.go) builds the route index and matches the decoded `URL.Path`. Literal segments take precedence over `{id}`, followed by `{path...}`. Preserve repeated and trailing slashes. Register HEAD separately. |
| Middleware | In [native.go](native.go), native middleware calls `next(c)` once synchronously or returns early. Once a downstream HTTP handler writes the response, native middleware can only observe the status. Use `Around` in [middleware.go](middleware.go) to include unmatched requests. |
| JSON and responses | [json_binding.go](json_binding.go) uses Omnison for strict decoding and reuses buffers. Public responses in [reply.go](reply.go) must never reference buffers returned to a pool. |
| Server lifecycle and adapters | [server.go](server.go) manages the default server. FastFlux selects the engine in [managed.go](fastflux/managed.go), converts requests in [request.go](fastflux/request.go), and adapts standard handlers in [mixed.go](fastflux/mixed.go). Copy any data needed by background work before the handler returns. Pooled requests, URLs, and bodies may be reused. |
| MCP and logging | [mcpflux](mcpflux/) and [fluxlog](fluxlog/) provide optional adapters. The [agent example](examples/agent/main.go) discovers and calls tools. The [signedhook example](examples/signedhook/) verifies webhook signatures. |

## Verify changes locally

The root module and `fastflux/` require Go 1.26 or later. The `benchmarks/` module requires Go 1.26.10 or later. Both nested modules use `replace` directives to reference local code. The repository and [CI](.github/workflows/) use Go 1.27.5. Keep fasthttp and Gin dependencies in their respective submodules.

Run the relevant checks from the repository root. The root `go test ./...` skips both nested modules. Check all three modules when changing shared routing, context, or JSON behavior.

```sh
gofmt -l .
go vet ./... && go test -race -cover ./...
(cd fastflux && go vet ./... && go test -race ./...)
(cd benchmarks && go vet ./... && go test -bench . -benchtime=100x ./...)
```

For performance changes, compare `ns/op`, `B/op`, and `allocs/op` across repeated runs with the same Go version, CPU count, and flags. These microbenchmarks exclude network I/O. See [Performance and limitations](README.md#performance-and-limitations) for end-to-end throughput.

```sh
go test -run '^$' -bench '^BenchmarkCompile$' -benchmem -cpu 1 -count 6 .
(cd fastflux && go test -run '^$' -bench '^BenchmarkNative' -benchmem -cpu 1 -count 6 .)
(cd benchmarks && go test -run '^$' -bench '^BenchmarkRouter$/(Static|Param|Multi|JSON)/^OmniFlux$' -benchmem -cpu 1 -count 6 .)
```
