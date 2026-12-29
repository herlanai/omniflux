# 高并发复测与瓶颈分析

[路由、单键查询与网络吞吐](dispatch.md)分别给出当前工作区、`d43a9bb` 和 Gin v1.12.0 的结果。[复测脚本](dispatch.sh)交替运行新旧实现，保留每轮时间、分配字节和分配次数。普通长连接、流水线和关闭入口追踪的对照组分开记录。

[HTTP 与 Agent 性能复测](agent-api.md)对比新旧 FastFlux、标准 Flux、Gin、chi 和 HttpRouter，并测量 128 KiB 请求与真实 MCP 工具调用。

[FastFlux、Flux 与 Gin 同机对照](engines.md)使用 `fastflux.NewServer` 和 `flux.NewServer`，比较普通长连接与 HTTP/1.1 流水线，另设开启相同追踪规则的 Gin 对照组。[原始数据](engines.txt)包含四轮吞吐和延迟。普通长连接的样本区间有重叠，流水线数据只适用于支持批量发送独立请求的客户端和代理。

[新旧入口对照](managed.md)比较旧版 `fastflux.New`、新版 Auto 和混合服务中原生 JSON 路由的开销。

## 早期传输与追踪测试

- [HTTP 传输层复核](transport.md)记录引入统一入口之前的六轮 HTTP/1.1 对照和流水线测试。
- [默认追踪复测](trace-performance.md)包含小 JSON GET、长短对话 POST、处理器微基准和服务端调度对照。

## 默认追踪上线前的历史测试

测试环境为 Apple M2 Max、macOS arm64、Go 1.27.5、Omnic v0.1.3 和 Gin v1.12.0。服务端和负载生成器为独立进程，使用同一台机器的 CPU 和本机 TCP 回环。默认两端 GOMAXPROCS 均为 12。HTTP/1.1 长连接，每个客户端等待上一次请求完成后再发下一次。没有启用 TLS、访问日志、恢复中间件、模型调用或响应缓存。

当前基准使用 [Omnison v0.1.4](https://github.com/herlanai/omnison/tree/v0.1.4)。下方历史数据采集于更名和默认生成 `trace_id` 之前。当前版本的 HTTP 基准包含请求上下文、ID 生成和响应头写入开销。

## 小 JSON GET

[三轮原始记录](concurrency-http.txt)中 Baseline 为改动前保存的 Route + JSON，OmniFlux 为新 ServeJSON，Gin 使用 c.JSON。三个服务各有 202 条路由，都读取路径 ID、动态编码并返回同样的 JSON。所有请求逐个验证状态和完整响应。每次最多预热 16 个连接，预热后连续发起请求两秒，计时包括末批请求完成，轮换服务运行顺序。以下是每轮 QPS 与每轮 P99 分别取中位数，失败数均为零。

| 并发 | 原 QPS | 新 QPS | Gin QPS | 新版相对原版 | 原 P99 | 新 P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 96 | 97,370 | 98,497 | 97,619 | +1.2% | 4.370 ms | 4.401 ms | 4.565 ms |
| 384 | 102,158 | 108,778 | 108,868 | +6.5% | 16.228 ms | 13.743 ms | 12.480 ms |
| 768 | 106,529 | 107,413 | 106,304 | +0.8% | 22.302 ms | 26.396 ms | 22.725 ms |

384 并发相差 90 QPS，约 0.08%。768 并发下新版本的吞吐略高于 Gin，但 P99 慢 3.671 ms，最慢一轮 P99 达到 40.042 ms。三轮有重叠，无法认定任何一方有稳定的吞吐优势。按 384 并发下的 Gin 中位数，100 倍需要 10,886,800 QPS。当前数据与此目标相距很远。

## 为什么有时低于 Gin

1. **压测程序会引入锁竞争。** 初次分进程测试仍使用 httptest.NewServer。[单独采集的服务端剖析](concurrency-profiles.txt)显示，约 74.88% 的采样锁等待位于 httptest 的连接状态回调。它为两个框架都引入额外同步。现改用 [http.Server 与回环监听器](server_test.go)。这项修正改善测量方法，不能计为框架加速。
2. **传输和调度占主要开销。** 替换压测服务器后，约 72.11% 的服务端 CPU 样本位于系统调用，其他热点包括唤醒、调度和事件等待。按分配字节统计，请求头解析占 22.00%，Reply.write 和 Header.Clone 合计约 34.05%。CPU 样本和锁等待的分母不同，均不能当作请求耗时占比。
3. **路由优化的端到端收益有上限。** [移除测试锁后的对照](isolated-nethttp.txt)中，384 并发下绕开路由并写入预编码字节的 Plain 为 106,589 QPS，原 OmniFlux 为 108,297，Gin 为 103,151。三者范围接近，绕过路由没有带来数量级的提升。[旧压测对照](isolated-control.txt)第一轮 OmniFlux 开了剖析，单独保留，不参与最终比较。
4. **更换传输需要计入适配成本。** 在临时模块测试 [fasthttp v1.82.0](https://github.com/valyala/fasthttp/releases/tag/v1.82.0)。[探索性数据](transport-probe.txt)中，384 并发的原服务为 102,363 QPS，NewFastHTTPHandler 适配后为 94,071，原生固定字节响应为 104,744。该轮实验未将 fasthttp 引入核心模块。固定响应只做诊断。该实验最后一轮与另一项试跑短暂重叠，不用于验收。

这些实验表明，单机回环下框架外开销会掩盖处理器差异。它们不足以把每一轮落后都归于同一个原因。生产环境仍需独立负载机、更长的稳定窗口、固定请求速率、错误率和 P99 上限，并覆盖实际中间件。

## 框架改动

- [ServeJSON](../json_binding.go) 适合成功时固定返回 200 的 JSON 接口。它保留 Context，用 Omnison 直接追加到临时缓冲区，编码成功才提交响应。每份缓冲区自带 256 字节空间，扩容时才更新切片，Write 返回后清理。当时大于 64 KiB 的缓冲区不复用。需要自定义状态或响应头时继续使用 Route + Reply，已有接口不必迁移。
- AcceptJSON 直接解码到输入值，避免指针套指针，并在解码前拒绝顶层 null。操作上下文只在交给业务函数时转换为标准 context.Context。Recover 可直接复用外层访问观察器的响应状态。
- [五轮并发微基准](concurrency-router.txt)中，ServeJSON 为 34.65 ns/op、32 B、2 次分配，Route + JSON 为 36.49 ns/op、48 B、3 次分配，Gin 为 88.35 ns/op、64 B、4 次分配。并行基准用总耗时除以操作数，不能直接换算成网络 QPS 或单请求延迟。
- [五轮聊天 POST](concurrency-post.txt)采用独立连接，客户端和服务端同进程，96 并发、3,988 字节、32 条消息。优化前后中位吞吐从 55,949 到 56,616 QPS，差异约 1.2%。单独测处理器从 3.427 到 3.344 µs，分配从 1,817 B 和 10 次降到 1,721 B 和 8 次。此组与分进程 GET 的测法不同。

## 服务端并行度

[调度对照记录](concurrency-scheduler.txt)单独固定 384 个长连接和客户端 GOMAXPROCS=12，只改变服务端 GOMAXPROCS。每组独立进程，三轮轮换顺序，每轮两秒。全部请求成功。

| 服务端 GOMAXPROCS | OmniFlux QPS | Gin QPS | OmniFlux P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: |
| 4 | 113,626 | 112,053 | 8.883 ms | 9.211 ms |
| 8 | 110,066 | 108,806 | 10.821 ms | 11.502 ms |
| 12 | 108,349 | 107,508 | 12.929 ms | 13.619 ms |

此组中将服务端并行度从 12 降到 4 后，OmniFlux 中位吞吐增加 4.9%，P99 降低 31.3%。客户端和服务端仍共享物理 CPU，两边都从较低并行度获益。这个结果只适用于本次工作负载。框架不会改写全局调度配置。部署时可按容器 CPU 配额和真实业务负载逐档验证，尤其要单独测 CPU 密集型业务。

## 访问日志复测

在 `benchmarks` 目录运行 `go test -run '^$' -bench '^BenchmarkAccess$' -benchmem -benchtime=250ms -count=5`。每个请求经过路由和追踪 ID 生成，写一条访问日志。`Buffered/Fluxlog` 使用通用 `fluxlog.NewBuffer`，`Buffered/OmniLogBuffer` 使用 OmniLog 自带的 `omnilog.BufferSize`。两者均使用 64 KiB 缓冲区，计时包含末尾的 Flush。历史日志数据对应旧后端。

## 复测方法

从仓库根目录运行。需要允许进程打开本机临时端口。测试使用同一个基准程序启动服务端子进程。TestIsolated 默认比较原 Reply 写法、ServeJSON、Gin 和 Plain。设置 OMNIFLUX_BASELINE 为切换前已编译且支持 TestHTTPWorker 的测试程序绝对路径时，比较旧程序、ServeJSON 和 Gin。通过 OMNIFLUX_PROFILE 指定现有目录时只运行一次服务端采样，避免把采样开销计入正式对比。

```bash
cd benchmarks
dir=$(mktemp -d)
export GOMAXPROCS=12
go test -c -o "$dir/current.test"
OMNIFLUX_ISOLATED=1 "$dir/current.test" -test.run '^TestIsolated$' -test.v
OMNIFLUX_SCHEDULER=1 "$dir/current.test" -test.run '^TestScheduler$' -test.v
OMNIFLUX_ISOLATED=1 OMNIFLUX_PROFILE="$dir" "$dir/current.test" -test.run '^TestIsolated$' -test.v
go tool pprof -top "$dir/current.test" "$dir/server.cpu"
go tool pprof -top -alloc_space "$dir/current.test" "$dir/server.mem"
go tool pprof -top -cum "$dir/current.test" "$dir/server.mutex"
go test -run '^$' -bench '^Benchmark(ConcurrentJSON|ChatHandler)$' -benchmem -benchtime=500ms -count=5
go test -run '^$' -bench '^BenchmarkChatDedicated$' -benchmem -benchtime=1s -count=5
```

[并发测试源码](isolated_test.go) · [客户端与延迟统计](load_test.go) · [Omnic v0.1.1 历史测量](omnic-history.md) · [Segment、Sonic 与日志历史测量](segment-history.md)
