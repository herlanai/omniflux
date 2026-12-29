# OmniFlux

**English** · [简体中文](README.zh-CN.md) · [AI agent guide](AGENTS.md)

OmniFlux is a Go framework for HTTP services and Model Context Protocol (MCP) tools. Define a typed operation once, then call it locally, bind it to an HTTP route, or publish it as an MCP tool. All three entry points share validation and business logic.

The default **Flux** server uses Go’s `net/http`. The optional [FastFlux](fastflux/README.md) module can serve the same routes with `fasthttp`. The core module has no `fasthttp` dependency.

[Quick start](#quick-start) · [Choose a server](#choose-a-server) · [Example server](examples/hello/main.go) · [Agent client](examples/agent/main.go) · [Architecture and deployment (Chinese)](docs/architecture.md) · [Performance and limitations](#performance-and-limitations)

## Quick start

The core module and FastFlux require Go 1.26 or later. The benchmarks require Go 1.26.10 or later. The repository toolchain, CI, and container builds use Go 1.27.5.

From the repository root, start the [hello example](examples/hello/main.go). It uses `flux.NewServer` and listens on `127.0.0.1:8080` by default.

```bash
go run ./examples/hello
```

In a second terminal, run these commands from the repository root to call the same operation over REST and MCP.

```bash
curl -sS http://127.0.0.1:8080/v1/greet \
  -H 'Content-Type: application/json' -d '{"name":"Ada"}'
go run ./examples/agent -name Ada
```

Both calls return `{"message":"Hello, Ada!"}`. The example client discovers and calls the MCP tool without connecting to a language model.

- **Streamable HTTP** — Point your MCP client at `http://127.0.0.1:8080/agent/mcp`.
- **stdio** — Configure your client to launch `go run ./examples/hello -stdio` with the repository root as its working directory.

The example publishes only `greet` over MCP. HTTP also exposes `GET /v1/users/{id}` and the `/livez` and `/readyz` probes. The example has no authentication. Keep it on a trusted local network. By default, the MCP endpoint rejects requests that include an `Origin` header. See the [deployment guide (Chinese)](docs/architecture.md) for browser access, authentication, and tool authorization.

## Choose a server

Existing applications can keep `srv := flux.NewServer(addr)`. The default server supports standard HTTP handlers and middleware, streaming uploads, and cancellation on client disconnect. It runs the HTTP and MCP example above.

To use FastFlux, import `github.com/herlanai/omniflux/fastflux` and create `srv := fastflux.NewServer(addr)`. It defaults to `fastflux.Auto`. Set `srv.Mode` before startup to select another mode. Both servers provide `srv.Ready`, `srv.ListenAndServe(ctx, app)`, and `srv.Serve(ctx, ln, app)`. Both use `DrainDelay` and `ShutdownTimeout` for graceful shutdown.

| FastFlux mode | How it works |
| --- | --- |
| `fastflux.Auto` (default) | Uses `fasthttp` only for a native-only `*flux.Service` on a plain TCP listener with default HTTP settings. Otherwise the entire listener uses `net/http`. |
| `fastflux.Standard` | Always uses `net/http`. Choose this for HTTP/2, streaming uploads, or disconnect cancellation. HTTP/2 also requires the appropriate protocol or TLS configuration. |
| `fastflux.FastHTTP` | Requires plain TCP and default HTTP settings except for the address. Native routes run synchronously. An adapter handles standard HTTP handlers and middleware, so JSON, SSE, and WebSockets can share a port. |

**Auto selects the transport at startup.** Both `flux.MaxBody` and `flux.Capacity` are standard HTTP middleware. Adding either one, `flux.HTTP`, `flux.Files`, MCP routes, `WithFallback`, or `flux.Around` selects `net/http` in Auto mode. Changing only the constructor in the hello example therefore keeps it on `net/http`.

When using `fasthttp`, the server buffers uploads before routing. Set `srv.MaxRequestBodySize` to change the default 1 MiB limit. A client disconnect may leave the handler running. The low-level `fastflux.New(app)` still requires a native-only service. See [FastFlux configuration and limits](fastflux/README.md#choosing-a-transport).

Run the [mixed FastFlux example](fastflux/example/main.go) from the repository root. Port 8081 lets it run alongside the hello server.

```bash
(cd fastflux && go run ./example -mixed -addr 127.0.0.1:8081)
```

In a second terminal, request JSON and a stream of server-sent events. The first call returns `{"id":"42"}`. The second delivers three events one second apart.

```bash
curl -i http://127.0.0.1:8081/json/42
curl -N http://127.0.0.1:8081/events
```

## Define an operation

The examples import `github.com/herlanai/omniflux` as `flux`. OmniFlux uses [Omnison v0.1.4](https://github.com/herlanai/omnison/tree/v0.1.4) for JSON. The optional [mcpflux adapter](mcpflux/mcp.go) uses the [official MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) v1.9.1.

This simplified version of the hello example binds the operation to a POST route with `AcceptJSON` and publishes it as an MCP tool with `Publish`.

```go
hello := flux.DefineContext("greet", "Greet someone by name", greet).CheckContext(validate)

tools := mcpflux.New("omniflux-hello", "0.1.0")
mcpflux.Publish(tools, hello)

app := flux.Compile(
    flux.AcceptJSON("/v1/greet", hello).Through(flux.MaxBody(1 << 20)),
    mcpflux.Streamable("/agent/mcp", tools, mcpflux.Options{MaxBodyBytes: 1 << 20}),
)
```

The validator and the business function both receive a `flux.Context` and a typed input.

```go
type input struct {
    Name string `json:"name" jsonschema:"Name of the person to greet"`
}

type output struct {
    Message string `json:"message"`
}

func validate(_ flux.Context, in input) error {
    if strings.TrimSpace(in.Name) == "" {
        return flux.InvalidInput("name is required")
    }
    return nil
}

func greet(_ flux.Context, in input) (output, error) {
    return output{Message: "Hello, " + strings.TrimSpace(in.Name) + "!"}, nil
}
```

Call `hello.Call(ctx, input{Name: "Ada"})` locally without starting a server. `CheckContext` returns a new operation and leaves the original unchanged. The HTTP and MCP bindings are independent. Only operations you explicitly publish with `mcpflux.Publish` or `mcpflux.PublishWith` appear in that server's tool list.

### Tool discovery and results for agents

Keep `Publish` for general-purpose clients. It provides the structured result and a full JSON text fallback. For clients that read `structuredContent`, the following can replace the tool registration and binding above. Import `mcp` from `github.com/modelcontextprotocol/go-sdk/mcp`.

```go
tools := mcpflux.New("greetings", "1.0.0")
mcpflux.PublishWith(tools, hello, mcpflux.ToolOptions[output]{
    Title:       "Greet someone",
    Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
    Text:        func(out output) string { return out.Message },
})
agent := mcpflux.Streamable("/mcp", tools, mcpflux.Options{
    JSONResponse: true,
    MaxBodyBytes: 1 << 20,
})
app := flux.Compile(agent)
```

`Title` and `Annotations` help clients discover tools. Enforce authorization separately. `Text` runs on successful results. The SDK still validates and returns the complete object. A search tool can summarize the match count to avoid sending a second copy of the documents. Text-only clients will see just the summary. Omit the callback or return an empty string to keep the [MCP-recommended JSON fallback](https://modelcontextprotocol.io/specification/2025-11-25/server/tools#structured-content).

`JSONResponse` independently selects a single JSON response for ordinary RPCs. Keep the default SSE transport for progress updates on the request. Use named fields in `mcpflux.Options` when upgrading. See the [agent client](examples/agent/main.go) and [measurements](benchmarks/agent-api.md).

## Request context

Native middleware, route handlers, `DefineContext` operations, and `CheckContext` validators all receive a `flux.Context`. It implements Go's `context.Context`, so you can pass it directly to database calls, outgoing HTTP requests, and `context.WithTimeout`. The earlier name `flux.Input` remains available as a type alias.

Existing `flux.Define` and `Check` functions accept a standard `context.Context`. Use `flux.FromContext(ctx)` to read invocation details, or `flux.FromContext(r.Context())` in a `flux.HTTP` handler. With the native API, you can log the transport and operation directly.

```go
func greet(ctx flux.Context, in input) (output, error) {
    ctx.Logger().Info("greet", "transport", ctx.Transport(), "operation", ctx.Operation())
    return output{Message: "Hello, " + strings.TrimSpace(in.Name) + "!"}, nil
}
```

`ctx.Transport()` returns `flux.Web`, `flux.MCP`, or `flux.Local`. HTTP handlers can access `Pattern()`, `Path()`, `Query()`, and `Request`. MCP tools can read headers forwarded by the SDK. When no HTTP request is available, `Request` is nil. `RequestID()` reads the incoming `X-Request-ID` and returns an empty string if it is absent. Never use it for authentication.

Use `ctx.Query("page")` for a single lookup. It returns the first valid value, including an empty value, just like `ctx.Request.URL.Query().Get("page")`. If you need many keys or all values for repeated keys, parse `values := ctx.Request.URL.Query()` once and reuse it.

Use `ctx.Request`, its URL, and its body only while the handler runs. Native routes may reuse the request after the handler returns. For background work, copy the fields you need, such as `ctx.TraceID()`. If you need independent headers or a URL, use `ctx.Request.Clone(ctx.Context)` before returning. The clone still shares the body.

## Trace IDs

By default, OmniFlux assigns a `trace_id` before your code runs and returns it in the `X-Trace-ID` response header. Use it to correlate application logs, errors, and access logs. No tracing middleware is required.

```go
func order(ctx flux.Context) flux.Reply {
    ctx.Logger().Info("order lookup", "order_id", ctx.Path("id"))
    return flux.JSON(http.StatusOK, map[string]string{"trace_id": ctx.TraceID()})
}
```

- **Incoming requests.** OmniFlux first checks for a valid [W3C traceparent](https://www.w3.org/TR/trace-context/#traceparent-header) version `00`, then for a single `X-Trace-ID` header. The latter accepts 1–64 ASCII letters, digits, periods, underscores, or hyphens. A string of 32 zeros is invalid. If neither source provides a valid ID, OmniFlux generates a 32-character lowercase hexadecimal ID. Treat incoming IDs as untrusted correlation data.
- **Within the application.** Use `ctx.TraceID()` or the read-only `ctx.Get("trace_id")` in native code. For a standard Go context, use `flux.TraceID(ctx)`. Nested calls inherit the ID when you pass the context along. MCP tools and standalone local operations also receive IDs.
- **Outgoing requests.** To forward the ID to a trusted HTTP service, call `req.Header.Set(flux.TraceHeader, ctx.TraceID())`. OmniFlux leaves the global HTTP client unchanged. Use a tracing SDK if you need spans or sampling.

If another layer manages tracing, `app.WithoutHTTPTrace()` returns a copy that skips header inspection, ID generation and response trace headers at the service boundary, including 404 and 405 responses. The original service keeps its defaults. Existing context values still propagate. `Around`, `Observe`, `Recover`, FastFlux errors before routing, local calls and MCP can still establish traces independently. Without a trace in the context, `ctx.TraceID()` returns an empty string.

With the example server running, inspect the response headers and look for `demo-42` in the server logs.

```bash
curl -i http://127.0.0.1:8080/v1/greet -H 'X-Trace-ID: demo-42' \
  -H 'Content-Type: application/json' -d '{"name":"Ada"}'
```

## Build an HTTP service

```go
func user(ctx flux.Context) flux.Reply {
    return flux.JSON(http.StatusOK, map[string]string{"id": ctx.Path("id")})
}

func createUser(ctx flux.Context) flux.Reply {
    var input struct { Name string `json:"name"` }
    if err := ctx.Decode(&input); err != nil || input.Name == "" {
        return flux.Text(http.StatusBadRequest, "name is required")
    }
    return flux.JSON(http.StatusCreated, input)
}

func web() http.Handler {
    api := flux.Scope("/v1",
        flux.GET("/users/{id}", user),
        flux.POST("/users", createUser),
    ).Through(flux.Capacity(256), flux.MaxBody(1<<20))
    return flux.Around(flux.Compile(api), flux.AccessLog(nil), flux.Recover)
}
```

`GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`, and `OPTIONS` take a path and a handler. For custom methods or existing route declarations, use `flux.Route("PURGE /cache", purge)`.

- Use `flux.ServeJSON("/users/{id}", lookup)` when a successful response always returns HTTP 200. It defaults to GET and reuses the output buffer for direct writes.
- Use `flux.GET` or another method helper with a full `Reply` to choose the status code and response headers.
- Use `flux.HTTP` to mount a standard Go handler for streaming or connection upgrades.

Use `app := service.WithFallback(handler)` to create a service that delegates unknown paths. A known path with an unsupported method still returns 405. You can reuse route declarations under multiple prefixes. At startup, `Compile` detects conflicts and builds a read-only `Service`.

| Task | API |
| --- | --- |
| Define, validate, and call operations | DefineContext, CheckContext, Define, Check, Call |
| Expose an operation | AcceptJSON, mcpflux.Publish, mcpflux.Streamable |
| Compose routes and middleware | GET, POST, Route, ServeJSON, HTTP, HTTPMethod, Scope, Through, Compile, Around |
| Access request data | Context, FromContext, TraceID, Logger, Path, Query, Header, Decode, Set, Get, Lookup |
| Build responses | Empty, Text, JSON, XML, HTML, Bytes, Redirect |
| Stream events and serve static files | Event, Files |
| Run, protect, and observe a service | NewServer, Ready, Capacity, MaxBody, Recover, Observe, AccessLog |

## Native middleware

Use `Through` to attach a function to one route or an entire `Scope`. In this example, your application supplies `verifyToken`, which validates the credentials and returns a trusted user ID and a success flag.

```go
func Auth(ctx flux.Context, next flux.Next) flux.Reply {
    id, ok := verifyToken(ctx.Header("Authorization"))
    if !ok {
        return flux.Empty(http.StatusUnauthorized)
    }
    ctx.Set("user_id", id)
    return next(ctx)
}

func profile(ctx flux.Context) flux.Reply {
    return flux.JSON(http.StatusOK, map[string]any{"id": ctx.Get("user_id")})
}

func app() http.Handler {
    return flux.Compile(flux.GET("/profile", profile).Through(Auth))
}
```

- **Control flow.** Call `next(ctx)` once to continue synchronously, or return a `Reply` directly to skip the remaining middleware and handler. Outer scopes run first. Middleware within a group runs in declaration order and returns in reverse order.
- **Request data.** Share values with `Set` and `Get`. A missing key returns nil. Use `value, ok := ctx.Lookup(key)` to distinguish a missing key from a stored nil. Read keys set with `context.WithValue` through `ctx.Value`.
- **Response handling.** Mix standard HTTP layers and native middleware with `Through(flux.MaxBody(1<<20), Auth)`. To edit a reply, place the native middleware after the standard HTTP layers, modify `reply := next(ctx)`, and return it. Once control passes to a standard HTTP layer, `HTTP`, or `Files`, the downstream handler writes the response directly. The outer middleware receives only the status code.
- **Registration.** `Through` checks function signatures at registration time. Pass individual `flux.Layer` functions directly. For a `[]flux.Layer` slice, change `Through(layers...)` to `Through(layers)`. You can also pass `[]flux.Middleware` directly. `Around` accepts standard HTTP middleware and covers 404 and 405 responses.

## Verify webhook signatures

Attach the verifier to a route or scope with `Through`. This example imports `github.com/herlanai/omniflux/examples/signedhook`, reads a shared secret from the environment, and limits each body to 1 MiB.

```go
verify := signedhook.Verify([]byte(os.Getenv("WEBHOOK_SECRET")), 1<<20)
hooks := flux.Scope("/hooks",
    flux.POST("/orders", onOrder),
    flux.POST("/refunds", onRefund),
).Through(verify)

app := flux.Compile(hooks, flux.GET("/readyz", srv.Ready))
```

The [example verifier](examples/signedhook/verify.go) uses a custom HMAC-SHA256 protocol. An empty secret causes a panic at registration. To sign a request, the sender follows these steps.

1. Put the Unix timestamp in seconds in `X-Timestamp`.
2. Join the timestamp, HTTP method, request path including the raw query string, and raw body with a single newline (`\n`) between each part.
3. Compute the HMAC over those bytes and put the hexadecimal digest in `X-Signature`.

Run `go test -v ./examples/signedhook` to exercise the [signing and verification tests](examples/signedhook/verify_test.go).

Verify the signature before any middleware reads or changes the body. After verification, the handler can read the signed Unix timestamp as an `int64` with `ctx.Get("signed_at")` and decode the original body with `ctx.Decode`.

The verifier accepts timestamps from five minutes in the past to 30 seconds in the future. A valid request can be replayed within that window. For operations with side effects, such as creating orders, deduplicate requests by signed event ID. Use shared storage across replicas. For third-party webhooks, follow the provider's signing specification.

## Structured logging

The `github.com/herlanai/omniflux/fluxlog` package uses [OmniLog v0.0.1](https://github.com/herlanai/omnilog/tree/v0.0.1) to write JSON Lines. Application code can keep using Go's standard `slog` package.

```go
logger := fluxlog.New(os.Stderr).With(slog.String("service", "orders"))
slog.SetDefault(logger.Slog())
handler := flux.Around(app, fluxlog.Access(logger, "/livez", "/readyz"), flux.Recover)
```

Both `fluxlog.Access` and `flux.AccessLog` include `trace_id`. Calling `ctx.Logger().Info(...)` binds the current ID. With the adapter above, `slog.InfoContext(ctx, ...)` and `logger.Info().Ctx(ctx).Msg(...)` include it automatically. For another slog backend, wrap the handler with `slog.New(fluxlog.TraceHandler(handler))`. A plain `slog.Info(...)` call has no request context to supply the ID.

`fluxlog.New` returns an `*omnilog.Logger`. It defaults to Info and above, with UTC timestamps in RFC 3339 format. Existing calls to `fluxlog.Slog(logger)` still work. Use `logger.With(slog.String("service", "orders"))` to bind fields and `logger.SetLevel(omnilog.WarnLevel)` to change the level at runtime. Child loggers share the same level setting.

Access logs include the duration, status code, response body size in bytes, and matched route template. They omit query strings, request bodies, and path parameter values by default. See [buffered logging and custom observers (Chinese)](docs/architecture.md#访问日志).

## Performance and limitations

The [handler and network report](benchmarks/dispatch.md) covers six handler runs and seven rounds of isolated HTTP/1.1 tests on an Apple M2 Max. Four of 28 comparisons reached a 100× speedup. All four read one key from a long query string. With 512 plain parameters, Gin's median time divided by OmniFlux's was 281.44× for the first key, 108.52× for the last and 113.67× for a missing key. These results include the ARM64 scanner. With default tracing, OmniFlux took longer than bare Gin on static and parameterized routes returning 204.

Over TCP, a standard HTTP endpoint that returned the last of 512 values as JSON delivered 1.35× Gin's throughput. On a small JSON route with 384 ordinary clients, FastFlux Auto delivered 0.98× Gin's throughput. With six connections and a pipeline depth of 64, the ratio was 9.78×. These results depend on the workload and client.

### Earlier measurements

The [six-round comparison with Gin, chi and HttpRouter](benchmarks/agent-api.md) covers HTTP, pipelining, 128 KiB inputs and the official MCP client. At 384 ordinary HTTP clients, FastFlux Auto and Gin had similar throughput. For the 64-document tool result, opting into JSON and a summary reduced the response body from 32,411 to 16,237 bytes.

The [FastFlux, Flux, and Gin comparison (Chinese)](benchmarks/engines.md) measured a small, dynamically encoded JSON response from `GET /json/{id}` among 202 routes. The table shows median requests per second across four runs on an Apple M5 with Go 1.27.5 and HTTP/1.1 loopback connections. All 30,618,523 responses passed validation.

| Client and concurrency | Flux | FastFlux Auto | Gin | Gin with tracing |
| --- | ---: | ---: | ---: | ---: |
| Go `http.Client`, 96 clients | 113,373 | 111,741 | 116,624 | 104,503 |
| Go `http.Client`, 384 clients | 117,244 | 127,516 | 124,384 | 117,690 |
| Reused buffers, 384 connections, one request at a time | 147,873 | 143,187 | 147,680 | 147,498 |
| Reused buffers, 6 connections, pipeline depth 64 | 297,948 | 1,430,489 | 301,705 | 287,277 |

With ordinary keep-alive clients, FastFlux throughput was 4.2% below Gin at 96 clients and 2.5% above Gin at 384. Their sample ranges overlapped. **At pipeline depth 64**, FastFlux delivered 4.80× the throughput of Flux and 4.74× that of Gin. Each connection sent 64 independent requests before reading the responses in order. The client and any intermediaries must support HTTP/1.1 pipelining.

FastFlux Auto selected `fasthttp` for this native-only service. Flux and FastFlux kept their default trace IDs. Gin v1.12.0 ran in release mode, with `flux.Around` added only in the last column. The test excluded TLS, access logs, databases, and model calls. Measure mixed services, SSE, and MCP separately with your own workload.

[Raw results](benchmarks/engines.txt) · [P99 and reproduction steps](benchmarks/engines.md) · [Managed server comparison](benchmarks/managed.md) · [Earlier measurements](benchmarks/README.md)

## Verification

The repository contains three Go modules. Running `go test ./...` at the root covers the core module and its examples. Run these checks from the repository root to cover all three.

```bash
go vet ./...
go test -race -cover ./...
(cd fastflux && go vet ./... && go test -race ./...)
(cd benchmarks && go vet ./... && go test ./...)
```

Integration tests use ephemeral loopback ports and stdio subprocesses. The [full load test](benchmarks/engines.md#复测) runs only when explicitly enabled.

[Container build](Dockerfile) · [Three-replica deployment](deploy/kubernetes.yaml) · [MIT license](LICENSE)
