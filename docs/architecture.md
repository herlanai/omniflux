# OmniFlux 架构与运行约定

## 一次请求怎么走

```mermaid
flowchart TB
    LB["入口网关 · TLS / 身份验证 / 集群限流"] --> S["Service"]
    S --> A["副本 A"]
    S --> B["副本 B"]
    S --> C["副本 C"]
    A --> E["编译后的 Service"]
    E --> P["存活与就绪探针"]
    E --> R["REST 分组 · 并发上限 256"]
    E --> M["MCP 分组 · 并发上限 64"]
    R --> J["JSON 解码"]
    M --> T["Origin 检查 + SDK Streamable HTTP"]
    L["本地智能体 · stdio 独立进程"] --> SDK["MCP SDK 工具注册表"]
    T --> SDK
    Local["进程内调用 Call"] --> F
    J --> F["Operation · 校验与执行"]
    SDK --> F
    F -.-> D["按需接入数据库 / 队列 / 幂等记录"]
```

图中展开了一个副本。网关、持久化和队列由部署方提供。示例的业务函数不访问外部系统，HTTP 和 stdio 分别启动。没有内置集群协调器或共享会话数据库。

## 可选 HTTP/1.1 传输

默认的 `flux.NewServer` 始终使用 `net/http`。独立的 [FastFlux 模块](../fastflux/README.md#运行示例)提供 `fastflux.NewServer`，启动时为整个监听器选择一次传输方式。默认的 Auto 模式只在纯原生服务、普通 TCP 监听器和默认 HTTP 配置同时满足时使用 fasthttp。混合服务和包装后的处理器走 `net/http`。需要断线取消、流式上传或 HTTP/2 时，可以显式指定 `fastflux.Standard`。

显式选择 `fastflux.FastHTTP` 时，同一 HTTP/1.1 连接上的请求可以匹配不同类型的路由。普通原生请求在 fasthttp 回调中同步执行，标准 HTTP 处理器、中间件和协议升级等通过适配器执行。上传在路由前完整缓冲，默认上限为 1 MiB。原有底层入口 `fastflux.New(app)` 仍要求 `app.NativeOnly()` 为 true。见[新旧入口对照](../benchmarks/managed.md)和[三种服务端压测](../benchmarks/engines.md)。

受管连接在逐次核对当前字节后，可复用 Host、User-Agent、Accept 和 Accept-Encoding 的独立字符串，每项最多 256 字节。请求目标、授权头、Cookie、追踪 ID 和正文不参与复用。HTTP/1.1 流水线可尝试 `srv.WriteBufferSize = 16 << 10`，相对默认 4 KiB 每个活跃写入器多占约 12 KiB。此配置只影响 fasthttp，客户端和中间代理仍需支持批量发送请求。

## 操作与发布

应用先定义业务操作，再选择调用方式。一个 [Operation](../operation.go) 持有名称、工具描述、按序执行的检查函数和业务函数。操作的定义不包含路径、请求对象或 SDK 类型。定义时不会注册到任何全局表。

| 调用方式 | 绑定 | 错误边界 |
| --- | --- | --- |
| 进程内 | `op.Call(ctx, in)` | 保留原始结果和错误，便于调用方处理 |
| JSON POST | `flux.AcceptJSON(path, op)` | 解码后调用 Invoke，再将公开错误映射为 HTTP 状态和 JSON |
| MCP HTTP 或 stdio | `mcpflux.Publish(server, op)` | SDK 校验 schema 后调用 Invoke，将失败转换成工具错误 |

`CheckContext` 和 `Check` 都返回新值。不同版本的操作可以复用同一实现，互不增加校验规则。把需要所有入口执行的检查放在操作上。每次调用会先检查 context 是否已经取消，再按顺序检查输入，首个失败会阻止业务函数运行。运行中的取消依赖业务函数将 context 传递给下游。

`Invoke` 丢弃失败时的部分输出。InvalidInput 表示可公开的输入错误，HTTP 返回 400。取消和超时分别映射为 408、504。其他内部错误写入服务端日志，对外返回通用错误。服务端应限制日志访问并避免将敏感值写入错误。

## 从声明到只读服务

1. [Binding](../service.go) 描述端点或一组端点。`Scope` 组合前缀，`Through` 组合[原生中间件](../native.go)和标准 HTTP 中间件。同一声明可重复编译。外层作用域先执行，同一 Through 内从左到右进入。中间件直接返回即可拒绝请求。
2. `Compile` 展开作用域、检查冲突并按方法建立索引。错误的路径和重复路由在构建时触发 panic。每条具体路由独立构造中间件链，Capacity 的计数器由工厂创建，共用同一层的路由共享额度。`Around` 包裹整个服务，也能处理 404 和 405。
3. [路径索引](../index.go) 为 GET 与 POST 保留直接入口。先检查静态表，再检查固定前缀加末尾单参数的表，最后进入按段分支的树。两个表在计算字符串哈希前先用长度对 64 取模检查对应位。长度冲突仍会进行完整键匹配。树中无竞争的固定段直接比较字面量并检查分隔符，只有需要回退的路径才递归。优先级依次为字面量、单段参数、尾部通配符。复杂路径可能回溯，需按业务路由分布压测。
4. [Context](../context.go) 根据编译出的字节偏移和段数按需读取字段。匹配阶段无需保存捕获值或复用请求对象。普通端点返回 [Reply](../reply.go)，输出统一在 HTTP 边界提交。流式响应、WebSocket 和原生处理器走 `HTTP`，原生处理器可用 `Request.PathValue` 读取字段。
5. 路由表没有追加或删除接口。更新时编译新服务并滚动发布。业务闭包、中间件和 SDK 服务仍然可能持有状态，调用方应保证并发安全。

## 上下文生命周期

原生中间件与普通 HTTP 端点接收值类型 `flux.Context`，嵌入请求的标准上下文，路径字段描述由编译后的路由共享。保留 `Input` 类型别名。校验与业务执行使用同一份调用元数据。每次进入操作都会设置当前操作名，嵌套操作返回后外层名称保持不变。通过 `flux.FromContext` 恢复元数据时保留派生上下文的 deadline、取消原因和中间件值。

| 场景 | 获取方式 | 可用信息 |
| --- | --- | --- |
| 原生中间件与普通 HTTP 路由 | 直接接收 flux.Context | 请求、路由模板、路径字段、查询参数、请求头 |
| 原生 HTTP 处理器 | flux.FromContext(r.Context()) | 同上，另可调用 r.PathValue |
| JSON 操作 | DefineContext 和 CheckContext 直接接收 flux.Context | HTTP 信息和操作名 |
| MCP 工具 | DefineContext 直接接收 flux.Context | SDK 上下文、操作名、协议来源，HTTP 模式下还可读取 SDK 转交的请求头 |
| 进程内调用 | DefineContext 直接接收 flux.Context | 调用方上下文和操作名，传入普通上下文时来源为 Local |

`Through` 在注册时校验中间件签名。`Compile` 将紧邻原生端点的中间件预先组合成 `func(Context) Reply`。原生链通过 `next(ctx)` 同步调用下游，返回的 `Reply` 可以在写出前修改。对 `ServeJSON` 和 `AcceptJSON`，需要返回完整响应时使用独立的 JSON 字节切片，直接写出时保留缓冲区复用。跨入标准 HTTP 层或流式处理器后，由下游负责写出，外层原生中间件只能观察状态码。

标准引擎为请求附加追踪上下文时，纯原生路由从池中借用 `http.Request` 浅拷贝，整条同步调用链结束后清空并归还。包含标准 HTTP 中间件、`flux.HTTP`、外层 `Around` 或回退处理器的调用仍通过 `WithContext` 持有请求副本，以便兼容可能在外层返回后继续执行的处理器。FastFlux 原生路径使用传输层独占的请求对象，每次请求都创建独立的[上下文](../fastflux/context.go)。首次调用 `Done()` 时才向连接注册取消通知。处理器返回或受管连接关闭后，已保存的上下文仍能观察到取消。

[`Context.Query`](../query.go) 按需查找一个键，遇到重复键取首个有效值。普通字段可以跳过，遇到可能编码键名的 `%` 或 `+` 时按原顺序解码。ARM64 用向量指令筛选候选位置，在 Go 中核对完整键。其他架构、`purego` 和竞态构建使用纯 Go 路径。长查询先检查字段总数，遵循 Go 默认的 10,000 个参数限制。自定义 `urlmaxqueryparams` 时交给 `net/url` 处理。要处理大量键或保留重复值时，直接解析一次 `Request.URL.Query()`。

同一条原生链内的上下文副本共享请求级存储。首个键值直接存放在存储结构中，第二个不同的键才会分配 map。没有原生中间件的普通路由仅在调用 `Set` 时创建存储。标准 HTTP 层通过 `r.WithContext` 派生上下文时需保留父上下文。已有操作可继续使用 `Define` 和 `Check`，通过 `flux.FromContext(ctx)` 访问请求数据。

[追踪 ID](../trace.go) 通过私有上下文键传递，与可写的请求级数据分开。HTTP 入口复用已有上下文中的 ID，否则依次检查 `traceparent` 版本 00 与 `X-Trace-ID`。没有有效来源时用 `crypto/rand` 为独立的 ChaCha8 随机数流提供 32 字节种子。每个流一次只由一个调用方使用，最多生成 4096 个 128 位 ID 后重新播种。每 8 个 ID 编码到一个只读字符串中，保留单个生成的 ID 最多会保留 256 字节的编码数据。追踪 ID 仅供日志关联，不用于鉴权。默认响应包含 `X-Trace-ID`，覆盖提前拒绝、404、405 和流式处理器。原有 `RequestID()` 只读取 `X-Request-ID`。

外部系统已管理追踪时，可以使用 `app.WithoutHTTPTrace()` 返回的服务副本。此副本保留请求上下文，跳过路由入口的自动追踪。`Around`、`Recover`、`Observe` 和 FastFlux 的路由前错误处理仍会独立建立追踪。FastFlux 的混合模式通过 `Recover` 包装标准 HTTP 处理器。

MCP 有状态会话可能跨多个 HTTP 请求。适配器把当前 HTTP 追踪 ID 放进每条 RPC 的元数据，避免复用建立会话时的 ID。stdio 和本地根调用缺少上游 ID 时自行生成，嵌套调用沿用传入的上下文。该功能只做日志关联，不采集 span。

请求结束后不要持有请求体、请求对象或其引用。stdio 和本地调用没有可读取的 HTTP 请求。

## JSON 编解码

HTTP 和智能体示例输出采用 [Omnison v0.1.4](https://github.com/herlanai/omnison/tree/v0.1.4)。MCP 封包和 schema 校验由 [Go SDK v1.9.1](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.9.1) 负责。SDK 内部仍间接使用 Segment。单独导入 OmniFlux 的 HTTP 核心不需要 Segment。

- [Context.Decode 和 AcceptJSON](../json_binding.go) 使用 omnison.UnmarshalStrict，拒绝无效 UTF-8、未知结构体字段和尾随内容。AcceptJSON 在解码前拒绝顶层 null，直接将请求体解码为输入类型。Context.Decode 仍允许 JSON null。普通字符串在请求缓冲区归还后仍然有效。自定义 UnmarshalJSON 如需保留传入字节，仍要自行复制。
- [JSON 与 SSE](../reply.go) 使用 omnison.Marshal，生成由调用方持有的字节切片。ServeJSON 与 AcceptJSON 直接写出时使用 omnison.Append，编码成功后才提交响应。FastFlux 原生路径直接在 fasthttp 响应缓冲区编码，发送前由引擎持有。标准 HTTP 路径在 Write 返回后才清理和复用临时缓冲区。
- 标准 HTTP 的响应缓冲区自带 256 字节存储。小缓冲池复用容量不超过 64 KiB 的读写缓冲区。长对话额外共用一个非阻塞的读写缓冲池，最多闲置 32 份，每份容量不超过 256 KiB，合计最多 8 MiB。读取请求时按 Content-Length 决定是否尝试借用大缓冲区，写出时每条路由只记录上次响应是否适合大缓冲池。池空时按实际读写扩容，归还前清理已用区域。该阈值不限制请求大小，外部入口仍需 MaxBody。
- Omnison 原生处理常见结构体、切片和 omitzero，并为 `map[string]string` 提供专用编码路径。部分复杂类型会走库内标准库兼容路径。结构体基准的结果不一定适用于动态对象。Map 键排序和 HTML 转义由编码器处理。示例客户端使用 omnison.NewLineEncoder，每条结果追加一个换行符。

## 访问日志

[flux.Observe](../middleware.go) 将追踪 ID、方法、路由模板、状态、响应体字节数、耗时与中断标记传给并发安全的回调，同时传入请求上下文。把访问日志放在 Recover 外层，以看到恢复后的 500。两层相邻时共享同一份响应状态，避免嵌套统计。流式请求结束时记录，已经提交后发生中断则保留原状态并设置 aborted。无可用状态时用 0，字节计数不含头部和连接劫持之后的流量。

[fluxlog](../fluxlog/fluxlog.go) 使用 [OmniLog v0.0.1](https://github.com/herlanai/omnilog/tree/v0.0.1)。`fluxlog.Access` 将 `flux.Access` 传给 `logger.Access`，由 OmniLog 按状态选用 info、warn 或 error，支持按 URL.Path 精确跳过探针。默认不读取请求体、查询字符串、真实路径参数和代理头。请求 ID 等外部字段需要调用方先验证。New 默认逐条同步写，多个 goroutine 应共享同一个 logger。`fluxlog.New` 配置 `omnilog.TraceSource(flux.TraceID)`，原生事件与 `logger.Slog()` 均能从派生的标准上下文中读取追踪 ID。`ctx.Logger()` 直接绑定该字段。`flux.AccessLog` 仍可直接使用任意 slog.Handler。

需要批量输出时可用 `logger := fluxlog.New(out, omnilog.BufferSize(64<<10))`。非阻塞的错误回调可通过 `omnilog.OnError` 设置。已有的 `fluxlog.NewBuffer` 仍可独立使用，避免叠加两层缓冲。缓冲区满时写入下游，下游阻塞仍会传递给请求。应用应按容许的可见延迟定期调用 `logger.Flush()`，停服排空后再调用并检查错误。进程异常退出可能丢失未刷出的记录，示例服务使用同步输出。库不启动后台线程，也不改动全局日志设置。

## HTTP 约定

- 使用 `flux.GET("/users/{id}", handler)` 或 `flux.POST("/users", handler)` 注册普通端点。方法与路径直接传给绑定逻辑。标准库处理器可用 `flux.HTTPMethod(http.MethodGet, "/events", handler)`。兼容入口 `Route` 和 `HTTP` 仍支持组合字符串，仅在注册时拆分一次。编译后的路由模板仍含方法，便于 `Context.Pattern()` 和访问日志区分同一路径的不同方法。
- `ServeJSON("/users/{id}", lookup)` 默认为 GET，显式写法 `ServeJSON("POST /search", search)` 仍可用。`AcceptJSON` 固定注册 POST。
- 单段参数匹配非空段。`/files/{path...}` 捕获剩余部分，去掉分隔斜杠。字段名使用合法 Go 标识符。使用解码后的 URL.Path，保留末尾和重复斜杠，%2F 会成为分隔符。网关与应用应采用一致的路径策略。
- HEAD 和 OPTIONS 单独声明。方法不匹配时返回 405 和 Allow，未知路径返回 404 或交给 WithFallback。业务上下文通过 Request.Context 传递。路由中间件在匹配后运行，避免在其中改写路径。
- Recover 捕获同一个服务 goroutine 的 panic，写头前返回 500，已提交时让 net/http 中断响应。MCP RPC 有独立的恢复中间件。业务自行启动的 goroutine 需要自行处理 panic。AccessLog 记录路由模板、状态和耗时，建议放在 Recover 外层。
- MaxBody 对已知超长请求直接返回 413。分块传输在读取时产生 *http.MaxBytesError，AcceptJSON 会将其映射为 413。Context.Decode 拒绝未知结构体字段和多个 JSON 值。表单、上传和 Cookie 直接使用标准库。

## MCP 和智能体

[mcpflux](../mcpflux/mcp.go) 直接使用 [官方 Go SDK](https://github.com/modelcontextprotocol/go-sdk)。传输设计参考 [MCP Streamable HTTP 与 stdio](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)。协商能力取决于 SDK 版本与客户端。已测客户端和服务端使用同一 SDK 版本，未做跨语言全量一致性认证。

| 模式 | 适用场景 | 部署约束 |
| --- | --- | --- |
| 默认无状态 HTTP | 发现工具、单次调用、横向扩容 | 每个请求独立。SDK 对独立 GET 流和 DELETE 返回 405，不支持依赖会话的反向请求 |
| Stateful | 需要会话相关交互 | 开启 Options.Stateful，按 Mcp-Session-Id 路由到所属副本。空闲超时 10 分钟。副本丢失后须重新初始化 |
| stdio | 本地智能体启动子进程 | 标准输出仅用于协议，日志写标准错误。HTTP 的鉴权和限流不会生效 |

Publish 只将选定的操作公开为工具，SDK 从类型推导 schema。HTTP 采用 Omnison 严格解码，MCP 另有 schema 校验，两者对字段缺失、大小写等情况的处理可能不同。必须把必填项、业务约束、租户权限放在共享函数中。InvalidInput 文本对外可见，普通内部错误隐藏细节。高级需求可以直接使用 SDK 的 AddTool、AddResource、AddPrompt 和 AddReceivingMiddleware。

HTTP 层的身份信息需要显式传入 MCP RPC 层。真实部署应在两个入口验证身份，使用 SDK 的认证机制或专门的 RPC 中间件提供可信身份，按工具与租户授权。不要把模型提供的参数当成身份。不带 Origin 的客户端也需要认证。默认拒绝带 Origin 的请求，浏览器接入需显式列入 AllowedOrigins，并在入口配置相应的 CORS 预检。示例没有实现 OAuth、审计存储或外部密钥管理。

## 可用性与部署

1. 在本地执行 `docker build -t omniflux-hello:dev .`。将镜像导入测试集群，或把清单镜像换成内部仓库的不可变版本。清单只创建 ClusterIP 服务。在隔离测试命名空间执行 `kubectl apply -f deploy/kubernetes.yaml` 和 `kubectl rollout status deployment/omniflux-hello`。
2. 默认三个副本，尽量分散到不同节点。滚动发布允许多一个副本，要求零不可用。PDB 在自愿驱逐时要求保留两个副本。节点故障、资源不足、跨区容灾仍需集群规划。
3. SIGTERM 后 readyz 立即返回 503，livez 保持存活。容器等待 5 秒让负载均衡更新，再关闭监听，最多等 30 秒让已有请求完成。Pod 终止宽限期为 45 秒。连接由应用接管后，例如 WebSocket，需要单独跟踪关闭。长任务应使用外部队列或显式续传。
4. 限流按进程内正在处理的 HTTP 请求计数，超过上限返回 503 和 Retry-After。64 与 256 是演示值。集群总配额和每租户预算要由外部网关或共享存储控制。长时间的模型推理应设置独立的执行并发上限与业务超时。客户端断开后的取消行为还取决于协商的 MCP 协议和 SDK。
5. 示例 HTTP 读写超时分别为 15 和 30 秒。长流需按业务调整写截止时间、反向代理缓冲和空闲超时。对有副作用的工具使用持久化幂等键，避免盲目重试。容器使用 scratch，调用外部 HTTPS 服务前需补充 CA 证书。

## 验收范围与后续指标

当前测试覆盖路由回退、并发请求隔离、过载释放、异常、健康切换、在途请求完成、SDK 会话和跨实例工具调用。跨实例测试在同一进程用两个独立 Service 模拟负载均衡切换。它不能证明节点宕机期间的可用性。

生产验收建议在独立压测机固定 CPU、内存、Go 版本、认证、中间件、TLS 和输入分布，分别压测 HTTP、tools/list、tools/call 和长流。逐档增加并发，记录吞吐、P50/P95/P99、首个事件耗时、错误率、RSS 和 GC。先约定尾延迟与失败率上限，再比较满足上限的最大稳定吞吐。滚动发布、手动中断副本、慢下游和重复调用都应单独演练。[处理器和网络复测](../benchmarks/dispatch.md)区分单键查询、完整路由、JSON 编解码与网络吞吐。单个场景的时间或分配倍数不能外推到整个服务。
