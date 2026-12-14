# FastFlux 统一入口对照测试

[最终六轮原始记录](managed.txt) · [压测客户端](wire_test.go) · [服务端和轮换顺序](isolated_test.go)

使用 Apple M5、macOS arm64、Go 1.27.5、fasthttp v1.82.0。客户端和服务端分进程运行在同一台机器上，均设 GOMAXPROCS=12。通过 TCP 回环访问 202 条路由中的 `GET /json/{id}`。保留动态 JSON 编码和追踪 ID，未开启 TLS、访问日志或模型调用。

- FastFlux 是改动前的 `f27f0f5` 测试程序，使用原生入口 `fastflux.New`。
- Auto 使用 `fastflux.NewServer` 和同一组原生路由。
- Mixed 给同一组路由加上 HTTP Fallback，显式指定 `fastflux.FastHTTP`。测量的是混合服务中原生 JSON 路由的吞吐，未同时施加 SSE 或 MCP 负载。

每组先预热，再持续发送两秒并等最后一批完成。每三轮轮换三种服务顺序，共两组。两种深度均使用复用缓冲区的客户端，逐条核对状态、响应头、追踪 ID 和完整 JSON。深度 1 每条连接同时只有一个请求。深度 64 需要客户端连续发送 64 个独立请求再按顺序接收响应。共校验 51,247,667 次响应，失败批次为零。

| 连接数 × 深度 | 服务 | QPS 中位数 | 相对旧版 | 批次 P99 中位数 |
| --- | --- | ---: | ---: | ---: |
| 384 × 1 | FastFlux | 145,862 | 基准 | 7.779 ms |
| 384 × 1 | Auto | 148,422 | +1.76% | 5.166 ms |
| 384 × 1 | Mixed | 146,231 | +0.25% | 7.025 ms |
| 6 × 64 | FastFlux | 1,201,607 | 基准 | 0.947 ms |
| 6 × 64 | Auto | 1,373,748 | +14.33% | 0.839 ms |
| 6 × 64 | Mixed | 1,335,325 | +11.13% | 0.892 ms |

普通长连接三组样本区间重叠。深度 64 时 Mixed 在 1,063,947 到 1,392,018 QPS 之间波动。批次 P99 衡量收齐一批的时间。连接数和深度同时改变，请按相同深度比较。生产负载下需按实际客户端、代理、协议、限流和流式连接比例复测。

[简单路径复用前的六轮](managed-before-url.txt)中，深度 64 的 Auto 中位数比同轮旧版低 3.7%。随后对仅含斜杠与非保留字符的原生请求复用 URL 存储。带查询串或转义字符等其他情况仍由 net/url 解析。两组运行期间基准吞吐也有波动，不能将全部差异归于 URL 优化。

[处理器微基准](managed-native.txt)使用 `GET /items/42`，包含适配和 JSON 编码，不包含网络。当前代码的 Strict 为 272 B、12 次分配，Auto 和 Mixed 均为 240 B、9 次分配。Strict 使用当前版本的低层入口，与上表的旧版基准不同。受管连接缓存了远端地址。

## 复测

先在旧版的 `benchmarks` 目录执行 `go test -c -o /tmp/fastflux-old.test .`，再回到新版仓库根目录执行以下命令。省略 `OMNIFLUX_FAST_BASELINE` 时使用当前版本低层入口作对照。

```sh
(cd benchmarks && GOMAXPROCS=12 OMNIFLUX_MANAGED=1 \
  OMNIFLUX_FAST_BASELINE=/tmp/fastflux-old.test \
  go test -run '^TestManaged$' -count=2 -v .)
(cd fastflux && go test -run '^$' -bench BenchmarkNative -benchmem -benchtime 300ms -count 3 .)
```
