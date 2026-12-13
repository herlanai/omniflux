# 默认追踪开启时的性能复测

测试环境为 Apple M2 Max、macOS arm64、Go 1.27.5、Gin v1.12.0、Omnison v0.1.4。旧版为提交 `5c7e86e`。新旧版均默认生成追踪 ID，绑定上下文并返回 `X-Trace-Id`。主要对照为 `gin.New()`，关闭调试模式，未注册追踪。所有网络测试使用本机 HTTP/1.1 长连接，关闭访问日志，不含 TLS、模型调用或业务响应缓存。每列取三轮中位数。

## 小 JSON 的网络吞吐

[分进程原始记录](trace-http.txt)覆盖 9,372,633 次请求，失败数为零。每个客户端预热后连续请求两秒，等待最后一批完成。每次校验状态码和完整响应体。两个进程的 GOMAXPROCS 都为 12，共用一台机器。三轮的服务顺序轮换，每轮使用独立服务进程。

| 并发 | 旧版 QPS | 新版 QPS | Gin QPS | 新版对 Gin | GinTrace QPS | Plain QPS | 新版 P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 96 | 97,652 | 97,147 | 99,493 | −2.4% | 95,507 | 98,097 | 4.663 ms | 4.277 ms |
| 384 | 105,587 | 103,079 | 107,474 | −4.1% | 106,463 | 109,137 | 17.778 ms | 14.488 ms |
| 768 | 110,490 | 109,114 | 108,475 | +0.6% | 108,798 | 108,264 | 21.900 ms | 23.700 ms |

- 两框架均有 202 条路由，从 `GET /json/42` 读取路径参数并动态编码 `{"id":"42"}`。GinTrace 用 `flux.Around` 包裹 Gin，额外执行 OmniFlux 的标准 HTTP 追踪逻辑。Plain 是只写相同预编码响应的 `net/http` 对照。
- 新版三个并发档的中位吞吐都略低于旧版，变化为 −0.5%、−2.4%、−1.2%。新旧版各档的观测范围重叠。384 并发时新版为 101,130–105,589 QPS，Gin 为 100,403–108,255 QPS。三轮数据无法证明小响应网络吞吐有稳定提升。
- 384 并发下要达到 Gin 的 10 倍，需约 107 万 QPS。即使绕开路由、追踪与动态 JSON 编码，Plain 也只有约 10.9 万 QPS。该对照受回环、客户端与服务端共享硬件影响，不能据此推断生产机器的绝对上限。

## 聊天 POST

两个框架都接收 32 条消息，限制请求体为 1 MiB，解码到相同结构，再完整编码返回。OmniFlux 使用 `AcceptJSON` 和 `MaxBody`，Gin 使用 `ShouldBindJSON`、`http.MaxBytesReader` 和 `c.JSON`。测试均使用合法输入，两者对非法输入的校验策略有差异。短对话为 32 条相同的文本，长对话交替使用两种角色、不同序号和重复的英文段落。Omnison 可以复用同一数组中重复的字符串，结果仅代表这两组固定样本。

[网络 POST 记录](trace-post.txt)使用同进程客户端和服务端，96 个并行客户端各有独立连接池。每个响应逐字节校验，计时包含客户端读写。测量方式与分进程 GET 不同。

| 请求体 | 旧版 QPS | 新版 QPS | Gin QPS | 新版对旧版 | 新版 / Gin |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 3,988 B | 58,666 | 56,531 | 36,685 | −3.6% | 1.54× |
| 135,098 B | 7,266 | 12,531 | 7,179 | +72.5% | 1.75× |

长对话的三轮吞吐由 7,196–7,413 QPS 提升至 11,213–12,669 QPS。客户端与服务端合计分配从每请求 1,269,303 B 降至 525,912 B。短对话仍走原有的小缓冲区路径，且使用标准 HTTP 请求体限制层 `MaxBody`，不适用纯原生请求副本复用。短对话中位吞吐有下降。

## 框架内部开销

[处理器原始记录](trace-micro.txt)绕过网络。Router 和 ChatHandler 串行处理请求，ConcurrentJSON 并行调用处理器。以下为串行数据，耗时不能直接换算为 HTTP QPS。

| 场景 | 旧版 ns/op | 新版 ns/op | Gin ns/op | GinTrace ns/op | 旧版 → 新版 B/op |
| --- | ---: | ---: | ---: | ---: | ---: |
| 静态路由 | 185.7 | 147.8 | 37.46 | 231.5 | 400 → 80 |
| 单参数 | 197.4 | 157.7 | 48.01 | 236.4 | 400 → 80 |
| 多参数 | 215.9 | 174.1 | 43.11 | 227.5 | 400 → 80 |
| 小 JSON | 252.7 | 214.2 | 292.8 | 503.2 | 432 → 112 |
| 短对话 | 3,593 | 3,612 | 19,893 | — | 2,123 → 2,137 |
| 长对话 | 125,264 | 59,273 | 427,526 | — | 866,614 → 150,422 |

纯原生路由在同步调用期间借用请求副本，返回时清空。追踪 ID 和 Go 上下文本身不复用。小 JSON 每请求分配从 6 次降至 5 次。裸 Gin 在静态和参数路由上零分配，仍有明显优势。新版本并行处理小 JSON 为 95.09 ns/op，裸 Gin 为 81.18 ns/op，GinTrace 为 221.6 ns/op。

长对话原先反复扩容并丢弃超过 64 KiB 的读写缓冲区。新版本另设上限为 32 份、每份最多 256 KiB 的非阻塞缓冲池。处理器单次分配从 29 次降至 13 次。长对话处理器约为 Gin 的 7.21 倍，包含网络与客户端后为 1.75 倍。

## 剖析与并行度

[CPU 与分配剖析](trace-profiles.txt)单独采样，未混入正式吞吐对比。CPU 样本占比和分配字节占比分别统计，均不能直接等同于请求延迟占比。

- 旧版串行小 JSON 处理器的分配字节有 73.94% 来自 `Request.WithContext`。标准 HTTP 中间件可能在外层返回后继续执行，因此仍使用独立请求副本。
- 新版并行小 JSON 处理器中，`crypto/rand.Read` 的累计 CPU 样本为 39.56%。此场景不含网络，框架每次都生成新的 ID。实际 HTTP 服务端的热点不同。
- 分进程 HTTP 服务端中，系统调用占旧版 CPU 样本的 73.55%，新版为 72.21%。新版 `syscall.write` 和 `syscall.read` 的累计占比分别为 40.05% 和 32.03%。请求头解析、响应头克隆和追踪仍有分配开销。仅靠减少路由匹配指令难以大幅提升此负载的吞吐。

[并行度对照](trace-scheduler.txt)固定 384 个客户端、客户端 GOMAXPROCS=12，仅调整服务端。每个配置三轮，均无失败。此组单独运行，不能把跨组波动计为代码优化收益。

| 服务端 GOMAXPROCS | 新版 QPS | Gin QPS | 新版 P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: |
| 4 | 112,023 | 111,842 | 9.853 ms | 9.545 ms |
| 8 | 108,607 | 107,494 | 11.770 ms | 14.005 ms |
| 12 | 107,194 | 106,156 | 15.081 ms | 14.444 ms |

本机 4 与 12 相比，新版 QPS 提高 4.5%，P99 降低 34.7%。Gin 也有类似变化。建议在目标环境用独立压测机复核 CPU 配额、并行度和延迟。框架保留 Go 运行时的默认设置。

## 复测方法

在仓库根目录运行。旧版 GET 使用原始基准程序。为旧版增加长对话和 Gin 对照时，仅将当前的 `chat_test.go` 复制到临时目录。原始记录中 `base`、`oldchat` 和 `Baseline` 指旧版，`final` 指新版。网络和处理器数据分别取三轮中位数。原始 POST 测试按旧版、新版交替顺序执行，第二轮反转。

```bash
dir=$(mktemp -d)
mkdir -p "$dir/old" "$dir/profile"
git archive 5c7e86e | tar -x -C "$dir/old"
export GOMAXPROCS=12
(cd "$dir/old/benchmarks" && go test -c -o "$dir/base" .)
cp benchmarks/chat_test.go "$dir/old/benchmarks/"
(cd "$dir/old/benchmarks" && go test -c -o "$dir/oldchat" .)
(cd benchmarks && go test -c -o "$dir/final" .)

OMNIFLUX_ISOLATED=1 OMNIFLUX_BASELINE="$dir/base" OMNIFLUX_TRACE_COMPARE=1 \
  "$dir/final" -test.run '^TestIsolated$' -test.v
OMNIFLUX_SCHEDULER=1 "$dir/final" -test.run '^TestScheduler$' -test.v
for round in 1 2 3; do
  order=(oldchat final)
  if [ "$round" = 2 ]; then order=(final oldchat); fi
  for app in "${order[@]}"; do
    subjects='^(OmniFlux|Gin)$'
    if [ "$app" = oldchat ]; then subjects='^OmniFlux$'; fi
    "$dir/$app" -test.run '^$' -test.bench "^Benchmark(Long)?ChatDedicated$/$subjects" -test.benchtime=1s -test.benchmem
  done
done
"$dir/base" -test.run '^$' -test.bench '^BenchmarkRouter$/./^OmniFlux$' -test.benchtime=300ms -test.count=3 -test.benchmem
"$dir/oldchat" -test.run '^$' -test.bench '^Benchmark(Long)?ChatHandler$/^OmniFlux$' -test.benchtime=300ms -test.count=3 -test.benchmem
"$dir/final" -test.run '^$' -test.bench '^Benchmark(Router|ConcurrentJSON|(Long)?ChatHandler)$' -test.benchtime=300ms -test.count=3 -test.benchmem
OMNIFLUX_ISOLATED=1 OMNIFLUX_PROFILE="$dir/profile" "$dir/final" -test.run '^TestIsolated$' -test.v
go tool pprof -top -cum "$dir/final" "$dir/profile/server.cpu"
go tool pprof -top -alloc_space "$dir/final" "$dir/profile/server.mem"
```
