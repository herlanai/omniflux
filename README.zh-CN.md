# OmniFlux

[English](README.md) · **简体中文** · [AI 项目指南（英文）](AGENTS.md)

OmniFlux 是一个 Go 框架。定义一次带类型的业务操作，就能在进程内调用、绑定到 HTTP 接口或发布为 MCP（Model Context Protocol）工具。三个入口共享校验规则和业务逻辑。

默认服务端 **Flux** 使用 Go 标准库 `net/http`。可选的 [FastFlux](fastflux/README.md#运行示例) 是独立模块，可在同一套路由上使用 `fasthttp`。只用默认服务端时，无需引入 `fasthttp`。

[本地体验](#本地体验) · [选择服务端](#选择服务端) · [完整服务](examples/hello/main.go) · [智能体客户端](examples/agent/main.go) · [设计与部署](docs/architecture.md) · [性能与限制](#性能与限制)

## 本地体验

核心模块和 FastFlux 要求 Go 1.26 及以上，压测模块要求 Go 1.26.10 及以上。仓库指定的工具链、CI 和容器构建均使用 Go 1.27.5。

在仓库根目录启动 [hello 示例](examples/hello/main.go)。它使用 `flux.NewServer`，默认监听 `127.0.0.1:8080`。

```bash
go run ./examples/hello
```

在另一个终端分别通过 REST 和 MCP 调用同一个函数。

```bash
curl -sS http://127.0.0.1:8080/v1/greet \
  -H 'Content-Type: application/json' -d '{"name":"Ada"}'
go run ./examples/agent -name Ada
```

两个入口均返回 `{"message":"Hello, Ada!"}`。示例客户端执行工具发现和调用，不连接大模型。支持 Streamable HTTP 的客户端可连接 `http://127.0.0.1:8080/agent/mcp`。本地 stdio 客户端可启动 `go run ./examples/hello -stdio`，将工作目录设为仓库根目录。

示例通过 MCP 只发布了 `greet` 工具。HTTP 还提供 `GET /v1/users/{id}` 和 `/livez`、`/readyz` 探针。示例未配置用户认证。不要将它直接暴露到公网。默认拒绝所有带 Origin 的 MCP 请求。浏览器接入、身份验证和工具授权见[部署约定](docs/architecture.md)。

## 选择服务端

已有项目可以继续使用 `srv := flux.NewServer(addr)`。默认服务端支持标准 HTTP 处理器、中间件、流式上传和客户端断线取消，适合上面的 HTTP 与 MCP 示例。

需要使用 FastFlux 时，在应用中导入 `github.com/herlanai/omniflux/fastflux`，改用 `srv := fastflux.NewServer(addr)`。默认使用 `fastflux.Auto`，可在启动前设置 `srv.Mode` 切换模式。两种服务端都提供 `srv.Ready`、`srv.ListenAndServe(ctx, app)` 和 `srv.Serve(ctx, ln, app)`，也都支持通过 `DrainDelay` 和 `ShutdownTimeout` 配置优雅停机。

| FastFlux 模式 | 选择规则 |
| --- | --- |
| `fastflux.Auto`（默认） | 仅当传入纯原生的 `*flux.Service`、普通 TCP 监听器且 HTTP 配置保持默认时使用 `fasthttp`。其他情况整个监听器使用 `net/http`。 |
| `fastflux.Standard` | 始终使用 `net/http`。需要 HTTP/2、流式上传或断线取消时选用。HTTP/2 还需配置相应协议或 TLS。 |
| `fastflux.FastHTTP` | 要求普通 TCP 监听器和默认 HTTP 配置（地址除外）。原生路由同步执行，标准 HTTP 处理器和中间件通过适配器运行，可在同一端口提供 JSON、SSE 和 WebSocket。 |

**自动选择发生在启动时。** `flux.MaxBody` 和 `flux.Capacity` 都是标准 HTTP 中间件。使用其中任意一个，或加入 `flux.HTTP`、`flux.Files`、MCP、`WithFallback` 或 `flux.Around`，都会让 Auto 选择 `net/http`。因此只替换 hello 示例的构造函数，实际使用的引擎仍是 `net/http`。

使用 `fasthttp` 时，请求体在路由前完整缓冲，默认上限为 1 MiB，可通过 `srv.MaxRequestBodySize` 调整。客户端断开时，请求上下文可能不会立即取消。底层入口 `fastflux.New(app)` 仍只接受纯原生服务。详见 [FastFlux 配置与限制](fastflux/README.md#运行示例)。

在仓库根目录启动 [FastFlux 混合示例](fastflux/example/main.go)。这里选用 8081 端口，可以和 hello 示例同时运行。

```bash
(cd fastflux && go run ./example -mixed -addr 127.0.0.1:8081)
```

在另一个终端请求 JSON 和事件流。第一个请求返回 `{"id":"42"}`，第二个请求每秒收到一条事件，共三条。

```bash
curl -i http://127.0.0.1:8081/json/42
curl -N http://127.0.0.1:8081/events
```

## 定义操作

示例将 `github.com/herlanai/omniflux` 导入为 `flux`。JSON 编解码使用 [Omnison v0.1.4](https://github.com/herlanai/omnison/tree/v0.1.4)，可选的 [mcpflux 适配器](mcpflux/mcp.go) 使用[官方 MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) v1.9.1。

下面从 hello 示例中提取了操作定义和发布逻辑。`AcceptJSON` 绑定 POST 路由，`Publish` 将同一操作加入 MCP 工具列表。

```go
hello := flux.DefineContext("greet", "Greet someone by name", greet).CheckContext(validate)

tools := mcpflux.New("omniflux-hello", "0.1.0")
mcpflux.Publish(tools, hello)

app := flux.Compile(
    flux.AcceptJSON("/v1/greet", hello).Through(flux.MaxBody(1 << 20)),
    mcpflux.Streamable("/agent/mcp", tools, mcpflux.Options{MaxBodyBytes: 1 << 20}),
)
```

校验函数和业务函数都接收 `flux.Context` 和具体的输入类型。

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

本地调用 `hello.Call(ctx, input{Name: "Ada"})` 无需启动网络服务。调用 `CheckContext` 会返回一个带新规则的操作，原值保持不变。给操作绑定 HTTP 路径不会把它加入 MCP 工具列表，只有显式调用 `Publish` 或 `PublishWith` 的操作才会被该服务器公开。

### 为 Agent 提供工具信息

公开给不同客户端的服务，可继续用 `Publish`，让 SDK 同时提供结构化结果和完整 JSON 文本。如果确认客户端会读取 `structuredContent`，可以将上面的工具发布和路由替换为下面的配置。这里的 `mcp` 来自 `github.com/modelcontextprotocol/go-sdk/mcp`。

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

`Title` 和 `Annotations` 便于客户端发现工具。只读提示不能用于鉴权。`Text` 只处理成功结果，对象的完整结构仍由 SDK 校验并返回。搜索类工具可用它返回命中条数，避免再发送整份文档列表。只读文本的客户端将只看到摘要。省略回调或返回空字符串可保留 [MCP 建议的完整文本](https://modelcontextprotocol.io/specification/2025-11-25/server/tools#structured-content)。

`JSONResponse` 独立控制普通 RPC 的单次 JSON 响应，默认保持 SSE。需要在请求中推送进度时保留默认值。升级时请按字段名构造 `mcpflux.Options`。参见[工具发现与调用示例](examples/agent/main.go)和[实测结果](benchmarks/agent-api.md)。

## 请求上下文

原生中间件、普通路由、`DefineContext` 业务函数和 `CheckContext` 校验函数直接接收 `flux.Context`，它实现了 Go 的 `context.Context`。可以直接传给数据库、下游 HTTP 请求和 `context.WithTimeout`。早期使用的 `flux.Input` 保留为类型别名。

已有的 `flux.Define` 和 `Check` 继续接受标准 `context.Context`，可用 `flux.FromContext(ctx)` 读取调用信息。`flux.HTTP` 处理器可用 `flux.FromContext(r.Context())`。使用原生接口时可以直接记录调用来源。

```go
func greet(ctx flux.Context, in input) (output, error) {
    ctx.Logger().Info("greet", "transport", ctx.Transport(), "operation", ctx.Operation())
    return output{Message: "Hello, " + strings.TrimSpace(in.Name) + "!"}, nil
}
```

`Transport()` 区分 `flux.Web`、`flux.MCP` 和 `flux.Local`。HTTP 路由可以读取 `Pattern()`、`Path()`、`Query()` 和 `Request`。MCP 工具可以读取 SDK 提供的请求头。没有 HTTP 请求时 `Request` 为 nil。请求 ID 来自传入的 X-Request-ID，未提供时返回空字符串，不用于鉴权。

只取一个查询参数时用 `ctx.Query("page")`。它与 `ctx.Request.URL.Query().Get("page")` 一样，返回首个有效值，包括空字符串。需要读取很多键或同名键的所有值时，用 `values := ctx.Request.URL.Query()` 一次解析后复用。

`ctx.Request`、URL 指针和请求体仅在处理器执行期间有效。原生路由可能在处理器返回后复用请求对象。后台任务请提前提取 `ctx.TraceID()` 等所需字段。若需独立保存请求头或 URL，可在返回前调用 `ctx.Request.Clone(ctx.Context)`，克隆后的请求仍共享原请求体。

## 默认链路追踪 ID

默认无需注册追踪中间件。OmniFlux 在进入业务代码前确定 `trace_id`，并在 HTTP 响应头 `X-Trace-ID` 中返回。拿到这个 ID 就能关联业务日志、异常日志和访问日志。

```go
func order(ctx flux.Context) flux.Reply {
    ctx.Logger().Info("order lookup", "order_id", ctx.Path("id"))
    return flux.JSON(http.StatusOK, map[string]string{"trace_id": ctx.TraceID()})
}
```

- HTTP 入口优先读取有效的 [W3C traceparent](https://www.w3.org/TR/trace-context/#traceparent-header) 版本 `00`，再读取单个 `X-Trace-ID`。后者允许 1 至 64 位 ASCII 字母、数字、点、下划线和短横线，拒绝 32 位全零值。没有可用值时自动生成 32 位小写十六进制 ID。外部传入的 ID 只用于关联日志，不参与认证。
- 原生中间件和业务函数使用 `ctx.TraceID()`，也可读取只读的 `ctx.Get("trace_id")`。标准 Go 上下文使用 `flux.TraceID(ctx)`。将上下文传给嵌套操作时沿用同一个 ID。MCP 工具和独立本地调用也会获得 ID。
- 向受信任的下游 HTTP 服务传递 ID 时，显式设置 `req.Header.Set(flux.TraceHeader, ctx.TraceID())`。框架不会修改全局 HTTP 客户端。需要完整的 span 和采样信息时可继续使用专门的追踪 SDK。

如果其他层已负责追踪，`app.WithoutHTTPTrace()` 会返回一个服务副本，跳过服务入口的追踪头检查、ID 生成和响应追踪头写入，包括 404 和 405。原服务保持默认行为。已有上下文值仍会传递。`Around`、`Observe`、`Recover`、FastFlux 路由前的错误处理、本地调用和 MCP 仍可独立建立追踪。上下文没有追踪信息时，`ctx.TraceID()` 返回空字符串。

运行上面的 hello 示例后，可用以下命令查看响应头，并在服务端查找 `trace_id` 为 `demo-42` 的日志。

```bash
curl -i http://127.0.0.1:8080/v1/greet -H 'X-Trace-ID: demo-42' \
  -H 'Content-Type: application/json' -d '{"name":"Ada"}'
```

## 组合 Web 服务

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

`GET`、`POST`、`PUT`、`PATCH`、`DELETE`、`HEAD` 和 `OPTIONS` 都只接收路径与处理函数。自定义方法和已有代码仍可使用 `flux.Route("PURGE /cache", purge)`。

成功时固定返回 200 的 JSON 端点可用 `flux.ServeJSON("/users/{id}", lookup)` 直接返回数据，默认使用 GET，直接写出时复用输出缓冲区。需要动态状态码或响应头时，用 `flux.GET` 等方法返回完整的 `Reply`。流式响应和升级连接可用 `flux.HTTP` 直接接入标准库处理器。使用 `app := service.WithFallback(handler)` 得到可接管未知路径的新服务。已知路径收到不支持的方法时仍返回 405。

路由声明可以复用到多个前缀下，`Compile` 会在启动时检查冲突并生成只读的 `Service`。

| 任务 | 入口 |
| --- | --- |
| 声明能力、校验和本地调用 | DefineContext、CheckContext、Define、Check、Call |
| 选择发布方式 | AcceptJSON、mcpflux.Publish、mcpflux.Streamable |
| 组合路由与策略 | GET、POST、Route、ServeJSON、HTTP、HTTPMethod、Scope、Through、Compile、Around |
| 获取请求数据 | Context、FromContext、TraceID、Logger、Path、Query、Header、Decode、Set、Get、Lookup |
| 生成响应 | Empty、Text、JSON、XML、HTML、Bytes、Redirect |
| 流式响应和静态资源 | Event、Files |
| 运行与保护 | NewServer、Ready、Capacity、MaxBody、Recover、Observe、AccessLog |

## 原生中间件

`Through` 可以接收普通函数，既能挂到单条路由，也能挂到整个 `Scope`。下面的 `verifyToken` 由业务方提供，负责校验凭证并返回可信用户 ID 和校验结果。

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

- `next(ctx)` 同步进入下一层，调用一次即可。直接返回 `Reply` 会跳过后续中间件和业务函数。外层作用域先执行，同一组中间件按声明顺序进入，返回时顺序相反。
- `Set` 和 `Get` 在当前请求中共享数据。`Get` 找不到键时返回 nil。`value, ok := ctx.Lookup(key)` 可以区分键不存在和已存入 nil。标准库 `context.WithValue` 的键通过 `ctx.Value` 读取。
- `Through(flux.MaxBody(1<<20), Auth)` 可以混用标准 HTTP 层与原生中间件。需要改写返回值时，将原生中间件放在标准 HTTP 层之后，使用 `reply := next(ctx)` 修改并返回。跨入标准 HTTP 层、`HTTP` 或 `Files` 后，下游直接写出响应，外层只能得到状态码。
- `Through` 在注册时检查函数签名。现有单个 `flux.Layer` 可以直接传入。已有 `[]flux.Layer` 切片请将 `Through(layers...)` 改为 `Through(layers)`，也支持直接传入 `[]flux.Middleware`。`Around` 继续接收标准 HTTP 中间件，覆盖 404 和 405。

## 回调验签中间件

通过 `Through` 给单个路由或整个 `Scope` 添加中间件。以下示例从环境变量读取共享密钥，限制请求体为 1 MiB。导入路径为 `github.com/herlanai/omniflux/examples/signedhook`。

```go
verify := signedhook.Verify([]byte(os.Getenv("WEBHOOK_SECRET")), 1<<20)
hooks := flux.Scope("/hooks",
    flux.POST("/orders", onOrder),
    flux.POST("/refunds", onRefund),
).Through(verify)

app := flux.Compile(hooks, flux.GET("/readyz", srv.Ready))
```

[验签示例](examples/signedhook/verify.go)采用自定义 HMAC-SHA256 协议，空密钥会在注册时触发 panic。发送端把 Unix 秒时间戳放入 `X-Timestamp`，将时间戳、HTTP 方法、含原始查询串的请求路径、原始请求体依次用单个换行符 `\n` 连接，计算 HMAC 后将十六进制结果放入 `X-Signature`。可运行 `go test -v ./examples/signedhook` 查看[签名及校验测试](examples/signedhook/verify_test.go)。

验签放在读取或改写请求体的中间件之前。通过后，业务函数可用 `ctx.Get("signed_at")` 读取已验签的 Unix 秒时间戳（`int64`），并用 `ctx.Decode` 读取原始请求体。时间戳最早允许五分钟前，最晚允许未来 30 秒。时间窗口内仍可重复投递，涉及订单等副作用时应按已签名的事件 ID 做幂等处理，多副本使用共享存储。接入第三方回调时遵循对方签名规范。

## 结构化日志

`github.com/herlanai/omniflux/fluxlog` 使用 [OmniLog v0.0.1](https://github.com/herlanai/omnilog/tree/v0.0.1) 输出 JSON Lines。业务日志可以继续使用标准库 `slog`。

```go
logger := fluxlog.New(os.Stderr).With(slog.String("service", "orders"))
slog.SetDefault(logger.Slog())
handler := flux.Around(app, fluxlog.Access(logger, "/livez", "/readyz"), flux.Recover)
```

`fluxlog.Access` 和 `flux.AccessLog` 都会输出 `trace_id`。`ctx.Logger().Info(...)` 直接绑定当前 ID。使用上述适配器后，`slog.InfoContext(ctx, ...)` 和 `logger.Info().Ctx(ctx).Msg(...)` 也会自动附带该字段。使用其他 slog 后端时，可用 `slog.New(fluxlog.TraceHandler(handler))` 包装。全局 `slog.Info(...)` 没有请求上下文，无法自动关联请求。

`fluxlog.New` 返回 `*omnilog.Logger`，默认记录 Info 及以上级别，时间为 UTC RFC3339。已有的 `fluxlog.Slog(logger)` 仍然可用。绑定字段改用 `logger.With(slog.String("service", "orders"))`，动态调级使用 `logger.SetLevel(omnilog.WarnLevel)`，子日志器共享级别设置。

每条访问日志包含耗时、状态、响应体字节数和路由模板。查询串、请求体和路径参数默认不记录。可使用 [Buffer 批量输出与自定义观察器](docs/architecture.md#访问日志)。

## 性能与限制

[处理器与网络报告](benchmarks/dispatch.md)记录了 Apple M2 Max 上的六轮处理器测试和七轮分进程 HTTP/1.1 测试。28 组直接对照中，4 组达到 100 倍，均为从长查询串中只读取一个键。使用 ARM64 向量搜索，在 512 个普通查询参数中查首项、末项和缺失键时，Gin 与 OmniFlux 的耗时中位数之比分别为 281.44×、108.52× 和 113.67×。启用 OmniFlux 默认追踪时，返回 204 的静态和参数路由仍是裸 Gin 更快。

通过 TCP 访问标准 HTTP 端点，读取 512 个参数的末项并返回 JSON，OmniFlux 吞吐为 Gin 的 1.35×。访问小 JSON 路由时，384 个普通长连接下 FastFlux Auto 吞吐为 Gin 的 0.98×，6 条连接使用深度 64 的流水线时为 9.78×。吞吐结果取决于请求内容、客户端与并发方式。

### 早期实测

[新旧版本、Gin、chi 与 HttpRouter 六轮对照](benchmarks/agent-api.md)包含普通 HTTP、流水线、128 KiB 输入和官方 MCP 客户端实测。普通 384 并发下 FastFlux Auto 与 Gin 吞吐接近。支持结构化结果的客户端在本组 64 条检索结果中启用 JSON 响应与摘要后，响应体从 32,411 字节降到 16,237 字节。

以下是 [FastFlux、Flux 与 Gin 同机对照](benchmarks/engines.md)的四轮中位吞吐量，单位为请求数/秒。测试在 Apple M5 上使用 Go 1.27.5，通过 HTTP/1.1 回环长连接访问 202 条路由中的 `GET /json/{id}`，动态编码小型 JSON。共校验 30,618,523 次响应，失败数为零。

| 客户端与并发方式 | Flux | FastFlux Auto | Gin | Gin + 同等追踪 |
| --- | ---: | ---: | ---: | ---: |
| Go `http.Client`，96 并发 | 113,373 | 111,741 | 116,624 | 104,503 |
| Go `http.Client`，384 并发 | 117,244 | 127,516 | 124,384 | 117,690 |
| 复用缓冲区，384 条连接逐次等待 | 147,873 | 143,187 | 147,680 | 147,498 |
| 复用缓冲区，6 条连接，每条流水线深度 64 | 297,948 | 1,430,489 | 301,705 | 287,277 |

普通长连接下，FastFlux 相比 Gin 在 96 并发时低 4.2%，在 384 并发时高 2.5%。两者样本区间重叠。**流水线深度为 64 时**，FastFlux 吞吐是 Flux 的 4.80 倍、Gin 的 4.74 倍。客户端要在每条连接上连续发送 64 个独立请求后再依次读取响应，中间代理也需要支持这种用法。

本次测试的 FastFlux Auto 运行纯原生路由，使用 `fasthttp`。Flux 和 FastFlux 都开启默认追踪。Gin v1.12.0 使用 Release 模式，最后一列另加 `flux.Around`。测试未启用 TLS、访问日志、数据库或模型调用。混合服务、SSE 和 MCP 需按实际负载单独评估。

[原始记录](benchmarks/engines.txt) · [P99 与复测命令](benchmarks/engines.md) · [新旧入口对照](benchmarks/managed.md) · [历史测试](benchmarks/README.md)

## 验证

仓库包含三个 Go 模块。根目录的 `go test ./...` 只覆盖核心模块及其示例。可在仓库根目录分别执行以下检查。

```bash
go vet ./...
go test -race -cover ./...
(cd fastflux && go vet ./... && go test -race ./...)
(cd benchmarks && go vet ./... && go test ./...)
```

集成测试会使用临时回环端口和 stdio 子进程。完整压测需[单独启动](benchmarks/engines.md#复测)。

[容器构建](Dockerfile) · [三副本部署示例](deploy/kubernetes.yaml) · [MIT 许可证](LICENSE)
