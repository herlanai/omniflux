# OmniFlux

**English** · [简体中文](README.zh-CN.md)

OmniFlux is a Go framework for HTTP services and Model Context Protocol (MCP) tools. Define a typed operation once, then call it in your process, expose it over HTTP, or publish it as an MCP tool. All three entry points share the same validation and business logic.

```go
hello := flux.DefineContext("greet", "Greet someone by name", greet).CheckContext(validate)

tools := mcpflux.New("hello", "0.1.0")
mcpflux.Publish(tools, hello)

app := flux.Compile(
    flux.AcceptJSON("/v1/greet", hello).Through(flux.MaxBody(1 << 20)),
    mcpflux.Streamable("/agent/mcp", tools, mcpflux.Options{}),
)
```

The examples import `github.com/herlanai/omniflux` as `flux`. OmniFlux uses Go's standard library for HTTP and [Omnison v0.1.4](https://github.com/herlanai/omnison/tree/v0.1.4) for JSON. The optional [mcpflux adapter](mcpflux/mcp.go) uses the [official MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) v1.9.1.

[Example server](examples/hello/main.go) · [Agent client](examples/agent/main.go) · [Architecture and deployment (Chinese)](docs/architecture.md) · [Benchmarks (Chinese)](benchmarks/README.md)

## Quick start

The module requires Go 1.25 or later. Development, CI, and container builds use Go 1.27.5. From the repository root, start the example server. It listens on `127.0.0.1` by default.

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

The example exposes the greeting operation without authentication. Keep it on a trusted local network. By default, the MCP endpoint rejects requests that include an `Origin` header. See the [deployment guide (Chinese)](docs/architecture.md) for browser access, authentication, and tool authorization.

## Define an operation

An operation takes a `flux.Context` and a typed input, then returns a result and an error. Attach validation to the operation so every caller follows the same rules. The opening example uses these types and functions.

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

Call `hello.Call(ctx, input{Name: "Ada"})` locally without starting a server. `CheckContext` returns a new operation and leaves the original unchanged. The HTTP and MCP bindings are independent. Only operations you explicitly publish with `mcpflux.Publish` appear in that server's tool list.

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

Use `ctx.Request` and its body only while the handler runs. Native routes may reuse the request after the handler returns. For background work, copy the fields you need, such as `ctx.TraceID()`. If you need independent headers or a URL, use `ctx.Request.Clone(ctx.Context)` before returning. The clone still shares the body.

## Trace IDs

OmniFlux assigns a `trace_id` before your code runs and returns it in the `X-Trace-ID` response header. Use it to correlate application logs, errors, and access logs. No tracing middleware is required.

```go
func order(ctx flux.Context) flux.Reply {
    ctx.Logger().Info("order lookup", "order_id", ctx.Path("id"))
    return flux.JSON(http.StatusOK, map[string]string{"trace_id": ctx.TraceID()})
}
```

- **Incoming requests.** OmniFlux first checks for a valid [W3C traceparent](https://www.w3.org/TR/trace-context/#traceparent-header) version `00`, then for a single `X-Trace-ID` header. The latter accepts 1–64 ASCII letters, digits, periods, underscores, or hyphens. A string of 32 zeros is invalid. If neither source provides a valid ID, OmniFlux generates a 32-character lowercase hexadecimal ID. Treat incoming IDs as untrusted correlation data.
- **Within the application.** Use `ctx.TraceID()` or the read-only `ctx.Get("trace_id")` in native code. For a standard Go context, use `flux.TraceID(ctx)`. Nested calls inherit the ID when you pass the context along. MCP tools and standalone local operations also receive IDs.
- **Outgoing requests.** To forward the ID to a trusted HTTP service, call `req.Header.Set(flux.TraceHeader, ctx.TraceID())`. OmniFlux leaves the global HTTP client unchanged. Use a tracing SDK if you need spans or sampling.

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

You can reuse route declarations under multiple prefixes. At startup, `Compile` detects conflicts and builds a read-only `Service`.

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

[FastFlux](fastflux/README.md) provides a compatible server entry point for Go 1.26+. Replace `flux.NewServer(addr)` with `fastflux.NewServer(addr)`. Auto selects fasthttp for native services on plain TCP with default settings and the standard server for mixed services. Choose `fastflux.Standard` for disconnect cancellation or `fastflux.FastHTTP` to serve mixed HTTP/1.1 routes with buffered uploads. Run `cd fastflux && go run ./example -mixed` for JSON and SSE. See the [managed server benchmarks](benchmarks/managed.md).

With 384 ordinary keep-alive clients, six-run median throughput was 106,993 requests/s for the default server, 108,579 for FastFlux and 107,288 for Gin. The ranges overlapped. With six connections each pipelining 64 independent GETs, FastFlux reached 1,314,470 requests/s versus 253,151 for Gin (5.19×). Both tests ran on loopback. No workload reached 100×. See the [transport report and raw measurements (Chinese)](benchmarks/transport.md).

### Earlier results

In the previous round with automatic trace IDs enabled, OmniFlux served 12,531 requests/s for a 135,098-byte chat POST, up from 7,266 before the change. Gin served 7,179 requests/s. For small JSON GETs, OmniFlux ranged from 4.1% below to 0.6% above Gin across the three concurrency levels. These loopback tests did not reach 10× Gin throughput. See the [previous report and raw data (Chinese)](benchmarks/trace-performance.md).

These historical measurements predate automatic trace IDs. The tests ran on an Apple M2 Max with Go 1.27.5, Omnic v0.1.3, and Gin v1.12.0. Separate client and server processes used persistent HTTP/1.1 connections over loopback. After warm-up, the client requested a small JSON response. Each value is the median of three runs.

| Concurrent clients | Original Route + JSON QPS | ServeJSON QPS | Gin QPS | ServeJSON P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 96 | 97,370 | 98,497 | 97,619 | 4.401 ms | 4.565 ms |
| 384 | 102,158 | 108,778 | 108,868 | 13.743 ms | 12.480 ms |
| 768 | 106,529 | 107,413 | 106,304 | 26.396 ms | 22.725 ms |

At 384 concurrent clients, `ServeJSON` improved median throughput by 6.5% over the original OmniFlux implementation. Throughput was close to Gin's. At 768 concurrent clients, OmniFlux had higher P99 latency. These results fall short of the 100× target. See the [profiles, raw results, and reproduction steps (Chinese)](benchmarks/README.md).

## Verification

```bash
go doc .
go doc ./mcpflux
go vet ./...
go test -race -cover ./...
```

Integration tests use ephemeral loopback ports and stdio subprocesses. Benchmarks live in a [separate module](benchmarks/README.md).

This release removes the routing and middleware APIs from earlier prototypes. Mount existing standard HTTP handlers with `flux.HTTP`, or delegate unmatched paths to `service.WithFallback(handler)`.

[Container build](Dockerfile) · [Three-replica deployment](deploy/kubernetes.yaml) · [MIT license](LICENSE)
