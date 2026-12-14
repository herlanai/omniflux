# OmniFlux

[English](README.md) · **简体中文**

一份 Go 业务操作，可以在进程内直接调用，也可以按需发布为 HTTP 接口或 MCP 工具。

```go
hello := flux.DefineContext("greet", "Greet someone by name", greet).CheckContext(validate)

tools := mcpflux.New("hello", "0.1.0")
mcpflux.Publish(tools, hello)

app := flux.Compile(
    flux.AcceptJSON("/v1/greet", hello).Through(flux.MaxBody(1 << 20)),
    mcpflux.Streamable("/agent/mcp", tools, mcpflux.Options{}),
)
```

这里的 `flux` 是 `github.com/herlanai/omniflux` 的导入别名。HTTP 传输使用 Go 标准库，JSON 编解码使用 [Omnison v0.1.4](https://github.com/herlanai/omnison/tree/v0.1.4)。可选的 [mcpflux](mcpflux/mcp.go) 适配层使用[官方 Go SDK](https://github.com/modelcontextprotocol/go-sdk) v1.9.1。

[设计与部署](docs/architecture.md) · [完整服务](examples/hello/main.go) · [智能体客户端](examples/agent/main.go) · [性能报告](benchmarks/README.md)

## 本地体验

模块最低版本为 Go 1.25，开发、CI 和容器构建使用 Go 1.27.5。在仓库根目录启动服务，默认只监听 127.0.0.1。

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

示例只提供公开的问候操作，未配置用户认证。不要将它直接暴露到公网。默认拒绝所有带 Origin 的 MCP 请求。浏览器接入、身份验证和工具授权见[部署约定](docs/architecture.md)。

## 定义操作

业务代码接收 `flux.Context` 和具体输入类型，返回结果和错误。输入校验写在操作上，所有入口共享。下面是开头示例所用的函数。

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

本地调用 `hello.Call(ctx, input{Name: "Ada"})` 无需启动网络服务。调用 `CheckContext` 会返回一个带新规则的操作，原值保持不变。给操作绑定 HTTP 路径不会把它加入 MCP 工具列表，只有显式 `Publish` 的操作才会被该服务器公开。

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

`ctx.Request` 和请求体仅在处理器执行期间有效。原生路由可能在处理器返回后复用请求对象。后台任务请提前提取 `ctx.TraceID()` 等所需字段。若需独立保存请求头或 URL，可在返回前调用 `ctx.Request.Clone(ctx.Context)`，克隆后的请求仍共享原请求体。

## 默认链路追踪 ID

无需注册追踪中间件。OmniFlux 在进入业务代码前确定 `trace_id`，并在 HTTP 响应头 `X-Trace-ID` 中返回。拿到这个 ID 就能关联业务日志、异常日志和访问日志。

```go
func order(ctx flux.Context) flux.Reply {
    ctx.Logger().Info("order lookup", "order_id", ctx.Path("id"))
    return flux.JSON(http.StatusOK, map[string]string{"trace_id": ctx.TraceID()})
}
```

- HTTP 入口优先读取有效的 [W3C traceparent](https://www.w3.org/TR/trace-context/#traceparent-header) 版本 `00`，再读取单个 `X-Trace-ID`。后者允许 1 至 64 位 ASCII 字母、数字、点、下划线和短横线，拒绝 32 位全零值。没有可用值时自动生成 32 位小写十六进制 ID。外部传入的 ID 只用于关联日志，不参与认证。
- 原生中间件和业务函数使用 `ctx.TraceID()`，也可读取只读的 `ctx.Get("trace_id")`。标准 Go 上下文使用 `flux.TraceID(ctx)`。将上下文传给嵌套操作时沿用同一个 ID。MCP 工具和独立本地调用也会获得 ID。
- 向受信任的下游 HTTP 服务传递 ID 时，显式设置 `req.Header.Set(flux.TraceHeader, ctx.TraceID())`。框架不会修改全局 HTTP 客户端。需要完整的 span 和采样信息时可继续使用专门的追踪 SDK。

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

成功时固定返回 200 的 JSON 端点可用 `flux.ServeJSON("/users/{id}", lookup)` 直接返回数据，默认使用 GET，直接写出时复用输出缓冲区。需要动态状态码或响应头时，用 `flux.GET` 等方法返回完整的 `Reply`。流式响应和升级连接可用 `flux.HTTP` 直接接入标准库处理器。路由声明可以复用到多个前缀下，`Compile` 会在启动时检查冲突并生成只读的 `Service`。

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

[FastFlux](fastflux/README.md) 提供与默认服务端一致的启动入口，要求 Go 1.26 及以上。将 `flux.NewServer(addr)` 换成 `fastflux.NewServer(addr)` 即可。默认配置下，普通 TCP 上的纯原生服务走 fasthttp，混合服务走标准库。依赖断线取消时请指定 `fastflux.Standard`。使用 `fastflux.FastHTTP` 可在同一个 HTTP/1.1 端口运行原生 JSON 和 SSE，上传会完整缓冲。运行 `cd fastflux && go run ./example -mixed` 体验示例。详见[新入口对照压测](benchmarks/managed.md)。

普通长连接 384 并发下，默认服务端、FastFlux 和 Gin 的六轮中位数分别为 106,993、108,579 和 107,288 QPS，样本区间重叠。客户端主动使用 HTTP/1.1 流水线时，6 条连接各连续发送 64 个独立 GET，FastFlux 为 1,314,470 QPS，Gin 为 253,151 QPS，约 5.19 倍。以上均为本机回环测试，没有达到 100 倍目标。详见[传输层复核与原始数据](benchmarks/transport.md)。

### 历史结果

上一轮开启默认追踪后，135,098 字节聊天 POST 吞吐从 7,266 提升到 12,531 QPS，Gin 为 7,179 QPS。小 JSON GET 在三档并发下相对 Gin 的差距为 −4.1% 到 +0.6%。本机回环测试未达到 Gin 的 10 倍。详见[上一轮剖析与原始记录](benchmarks/trace-performance.md)。

以下历史数据采集于默认生成追踪 ID 之前。测试在 Apple M2 Max 上使用 Go 1.27.5、Omnic v0.1.3 和 Gin v1.12.0。客户端与服务端分进程，使用本机 HTTP/1.1 长连接，预热后请求小 JSON。以下是三轮中位数。

| 并发 | 原 Route + JSON QPS | ServeJSON QPS | Gin QPS | ServeJSON P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 96 | 97,370 | 98,497 | 97,619 | 4.401 ms | 4.565 ms |
| 384 | 102,158 | 108,778 | 108,868 | 13.743 ms | 12.480 ms |
| 768 | 106,529 | 107,413 | 106,304 | 26.396 ms | 22.725 ms |

384 并发时相对原版的中位吞吐提高 6.5%。两框架的吞吐接近，768 并发时 OmniFlux 尾延迟更高。数据未达到 100 倍目标。详见[性能剖析、测试记录与复测方法](benchmarks/README.md)。

## 验证

```bash
go doc .
go doc ./mcpflux
go vet ./...
go test -race -cover ./...
```

集成测试使用临时回环端口和 stdio 子进程。性能测试放在[独立模块](benchmarks/README.md)。本版是一次破坏性重构，早期原型的路由和中间件接口已移除。已有的标准 HTTP 处理器可以通过 `flux.HTTP` 挂载，或用 `service.WithFallback(handler)` 接管未知路径。

[容器构建](Dockerfile) · [三副本部署示例](deploy/kubernetes.yaml) · [MIT 许可证](LICENSE)
