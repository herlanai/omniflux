# HTTP API 与 Agent 工具调用复测

**普通长连接下没有测出稳定的 QPS 优势。** 384 并发时，FastFlux Auto 比 Gin 高 0.19%，小于轮次波动。大输入和工具返回大量检索结果时，减少重复复制、编码和传输更有价值。所有数字来自[逐轮记录和单独采集的服务端剖析](agent-api.txt)。

## HTTP 对照

Apple M2 Max，macOS arm64，Go 1.27.5。客户端与服务端分进程同机运行，双方 `GOMAXPROCS=12`。使用 HTTP/1.1 回环连接，每组预热后计时 2 秒，6 轮轮换服务启动顺序。基线版本为 `d329b48`。表中 QPS 和 P99 分别取各轮中位数，P99 单位为毫秒。

| 服务 | 384 长连接 QPS | 单请求 P99 | 6 连接 × 深度 64 QPS | 每批 64 条 P99 |
| --- | ---: | ---: | ---: | ---: |
| FastFlux Auto，旧版 | 83,019 | 12.051 | 1,466,425 | 0.748 |
| FastFlux Auto，新版 | 83,433 | 11.561 | 1,526,979 | 0.702 |
| Flux 标准服务 | 83,548 | 12.131 | 236,643 | 2.498 |
| Gin v1.12.0 | 83,277 | 13.845 | 239,091 | 2.484 |
| HttpRouter v1.3.0 | 81,595 | 14.615 | 243,388 | 2.385 |
| chi v5.2.3 | 81,162 | 15.318 | 226,412 | 2.547 |

- [各框架](router_test.go)和[新增对照](peers_test.go)均注册 202 条路由，从路径读取 ID 并动态返回同一 JSON。Gin 使用 Release 模式和 `c.JSON`，chi 与 HttpRouter 使用 `encoding/json`，OmniFlux 使用 Omnison 并保持默认追踪。其它框架未额外生成追踪 ID。Auto 在纯原生服务上选择 fasthttp，其余框架使用 net/http。对照覆盖路由、编码和 HTTP 引擎的合计成本。
- 普通客户端使用 Go `http.Client`，逐个校验状态与正文，5,920,696 次成功，0 次失败。Auto 范围 71,090–93,997 QPS，Gin 为 78,183–91,076。Auto 较旧版中位数高 0.50%。回环测试共用 CPU，短窗口对调度和其它负载很敏感。
- [流水线客户端](wire_test.go)在读响应前连续写入 64 个独立请求，逐个验证顺序、状态、头、追踪策略和动态正文。46,924,544 次成功，0 批失败。Auto 是 Gin 的 6.39 倍，旧版已是 Gin 的约 6.13 倍。本次改动后中位数增长 4.13%，6 轮中有 5 轮高于旧版。客户端和中间代理必须支持这种请求方式。存在前后依赖的 Agent 调用无法直接套用此倍率。
- 单独剖析标准 OmniFlux 服务端，依次运行 96、384、768 个普通客户端。`syscall.rawsyscalln` 占 CPU 样本 68.87%，读写路径占主要部分。分配字节中，解析 MIME 头约占 20.5%，复制响应头约占 17.2%，设置追踪约占 16.3%。没有关闭追踪或取消逻辑来换取分数。该剖析不参与上表，也不能代表所有操作系统。

## 原生 API

交替运行两个版本的测试二进制，奇数轮先跑旧版，偶数轮先跑新版。每组 6 轮，单核，取中位数。包含 FastFlux 适配器和 JSON 处理，排除网络。128 KiB 用例读取一段 131,072 字节的字符串并返回长度。

| [场景](../fastflux/benchmark_test.go) | 旧版 ns/op | 新版 ns/op | B/op 旧 → 新 | allocs/op 旧 → 新 |
| --- | ---: | ---: | ---: | ---: |
| Auto GET，1 秒 | 879.05 | 769.00 | 240 → 224 | 8 → 7 |
| 小 POST，300 毫秒 | 1,236 | 1,102 | 336 → 304 | 16 → 14 |
| 4 KiB 输入，300 毫秒 | 2,366 | 2,097 | 4,353 → 4,336 | 12 → 11 |
| 128 KiB 输入，1 秒 | 25,343.5 | 18,839 | 131,386 → 131,340 | 12 → 11 |

FastFlux 在分发前已读取整个请求体。[解码器](../json_binding.go)现在直接消费框架自有读取器的未读部分，省去再次读入、清零和回收临时缓冲的工作。解码后的字符串仍拥有自己的数据，所以 128 KiB 用例时间下降 25.7%，分配字节数只略有变化。包装过的读取器继续经过原路径，保留限流和读取错误。原生请求复用传输层独占的请求结构，常见单值请求头复用请求内存。发送 JSON 时直接设置内容类型，写完才释放编码缓冲。

另按仓库要求分开运行了编译、原生适配和标准路由微基准。分开运行的 Auto 中位数从 888 增到 1,287 ns/op，后者范围 849–2,499 ns/op，受测量时段影响明显。交替运行时两组范围分别为 851–1,041 和 737–815 ns/op。标准路由 JSON 从 314 到 323 ns/op，均为 112 B 和 4 次分配。保留两组数据，避免把适配器微基准外推到标准服务。

## Agent 和 MCP

[测试](../mcpflux/benchmark_test.go)使用官方 Go SDK v1.9.1，经本机 TCP 访问无状态 Streamable HTTP 服务。连接与工具发现已预热，关闭压缩。每次执行一次有校验的 `tools/call`，核对全部 64 条文档及顺序。耗时包括客户端、服务端与验证。响应体按客户端实际读取的字节计，不含 HTTP 头。单核，每组 1 秒，交替 6 轮。JSON-RPC 请求 ID 的位数可能使体积相差几个字节。

| 模式 | 微秒/次 | 响应体字节/次 | 双端 B/op | 双端 allocs/op |
| --- | ---: | ---: | ---: | ---: |
| 旧版默认 SSE | 817.60 | 32,411 | 744,083 | 1,329 |
| 新版默认 SSE | 821.34 | 32,411 | 743,300 | 1,329 |
| 单次 JSON，完整文本 | 789.92 | 32,388 | 627,689 | 1,309 |
| 单次 JSON，摘要文本 | 433.65 | 16,237 | 351,508 | 1,239 |

同一操作的本地 `Call` 只返回预建的文档切片，旧版 130.3 ns，新版 130.0 ns，均为 128 B 和 3 次分配。默认 SSE 耗时区间重叠。仅启用 JSON 并没有显著缩小响应。再用 `Text` 把对象的文本副本改为命中条数，比新版 SSE 耗时低 47.2%，响应体小 49.9%，双端分配字节少 52.7%。模型推理、外部检索、数据库、TLS 和访问日志均未计入。此处没有测量模型 token 或推理成本。

[MCP 工具规范](https://modelcontextprotocol.io/specification/2025-11-25/server/tools#structured-content)建议为旧客户端同时提供完整 JSON 文本。[Go SDK](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.1/mcp/server.go)会自动生成这份文本。默认 `Publish` 延续该行为。只有能消费 `structuredContent` 的客户端才建议启用摘要。只读文本的客户端会丢失对象细节。需要进度推送的请求保留 SSE。两项选项独立，参见[中文示例](../README.zh-CN.md#为-agent-提供工具信息)。

## 设计参考与复测

按 [Poteto 排查手册](https://github.com/cursor/plugins/blob/main/pstack/skills/poteto-mode/playbooks/perf-issue.md) 和[基准清单](https://github.com/cursor/plugins/blob/main/pstack/skills/benchmark-checklist/SKILL.md)先确定基线，单独剖析，优先消除重复工作，再以相同负载验证。对比 [Gin](https://github.com/gin-gonic/gin/blob/master/BENCHMARKS.md)、[HttpRouter](https://github.com/julienschmidt/httprouter) 与 [chi](https://github.com/go-chi/chi) 时保留各自惯用的路径参数接口。参考 [Fiber](https://github.com/gofiber/fiber/blob/main/docs/intro.md) 对请求数据生命周期的约束。参考 [Eino 的工具接口](https://github.com/cloudwego/eino/blob/main/components/tool/interface.go) 和 [Google ADK 的 MCP 示例](https://github.com/google/adk-go/blob/main/examples/mcp/main.go)，将发现信息放在发布层，校验与业务逻辑仍由同一操作承担。没有对 Fiber、Eino 或 ADK 做跑分。

从仓库根目录执行。以下命令把旧版导出到临时目录，不改变当前工作树。省略 `OMNIFLUX_BASELINE` 时自动改为五个服务、五轮。测试不需要外部模型或 API 密钥。

```sh
work=$(mktemp -d)
mkdir "$work/base"
git archive d329b48 | tar -x -C "$work/base"
(cd "$work/base/benchmarks" && go test -c -o "$work/previous" .)
(cd benchmarks && go test -c -o "$work/current" .)
for mode in 1 pipeline; do
  GOMAXPROCS=12 OMNIFLUX_BASELINE="$work/previous" OMNIFLUX_PEERS="$mode" \
    "$work/current" -test.run '^TestPeers$' -test.v
done
mkdir "$work/profile"
GOMAXPROCS=12 OMNIFLUX_ISOLATED=1 OMNIFLUX_PROFILE="$work/profile" \
  "$work/current" -test.run '^TestIsolated$' -test.v
go tool pprof -top "$work/profile/server.cpu"
(cd fastflux && go test -run '^$' -bench '^Benchmark(Native|AgentInput)' -benchmem -cpu 1 -count 6 .)
go test -run '^$' -bench '^BenchmarkAgent$' -benchmem -cpu 1 -count 6 ./mcpflux
```

复测处理器前后差异时，把新增的 `fastflux/benchmark_test.go` 复制到临时基线同一路径。旧版 MCP 基准只保留 `Local` 和 `SSE`，用 `Publish` 和空 `Options`。分别用 `go test -c` 编译，按前述顺序交替运行两个版本，设置相同的 `-test.benchtime` 和 `-test.cpu=1`。
