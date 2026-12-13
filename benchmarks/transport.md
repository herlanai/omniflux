# OmniFlux HTTP 吞吐复核

本次复核聚焦 `GET /json/{id}` 的端到端 QPS，目标为同负载 Gin 的 100 倍。测试保留默认追踪，未达到目标。优化的主要收益来自 HTTP/1.1 流水线。普通客户端逐次发送请求时，两框架吞吐接近。

## 环境与比较方式

- Apple M2 Max，macOS arm64，Go 1.27.5，Gin v1.12.0，Omnison v0.1.4，fasthttp v1.82.0。客户端与服务端分进程，在同一台机器上通过 TCP 回环连接。默认两端 GOMAXPROCS 都为 12。未启用 TLS、访问日志或模型调用。
- [路由定义](router_test.go)包含 202 条路由。每个请求都解析路径参数、动态编码 JSON，逐条校验状态和完整响应体。没有缓存业务响应。Gin 使用 Release 模式的 `gin.New()` 和 `c.JSON`，未启用追踪。默认 OmniFlux 和 FastFlux 均使用同一个编译后的服务逻辑，自动生成并返回追踪 ID。
- Baseline 是本轮修改前保存的工作区程序，已经包含[上轮请求复用和大缓冲池](trace-performance.md)。OmniFlux 使用更新后的默认 `net/http`，FastFlux 使用[可选同步传输模块](../fastflux/README.md)。Baseline、默认 OmniFlux 和 Gin 使用相同的标准库服务器配置。
- 先预热每条连接，随后连续发送两秒，计时包含最后一批完成。每组轮换运行顺序。普通 HTTP 及流水线各运行两组三轮，表中分别取六次 QPS 和六次 P99 的中位数。服务端并行度扫描单独做三轮。首组普通 HTTP 与并行度扫描后补齐了超大请求的 413 错误映射，第二组复测前补了原生请求的临时上传文件清理。GET 测试不上传文件。

## 普通 HTTP/1.1 长连接

[第一组](transport-standard.txt) · [第二组](transport-standard2.txt) · [客户端实现](load_test.go)

每个 Go `http.Client` 有独立连接池。一条连接同时只有一个在途请求，收到响应后才发下一个请求。

| 并发 | 上轮 QPS | 默认 QPS | FastFlux QPS | Gin QPS | FastFlux 对 Gin | 默认 P99 | FastFlux P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 96 | 97,888 | 97,833 | 101,216 | 97,794 | +3.5% | 4.527 ms | 4.171 ms | 4.437 ms |
| 384 | 107,055 | 106,993 | 108,579 | 107,288 | +1.2% | 14.258 ms | 12.462 ms | 14.860 ms |
| 768 | 108,633 | 106,173 | 107,686 | 105,791 | +1.8% | 26.467 ms | 24.766 ms | 25.148 ms |

14,994,940 次请求均通过校验。FastFlux 的三档中位 QPS 均高于 Gin，但样本区间重叠。384 并发时 FastFlux 为 107,167–113,710 QPS，Gin 为 105,066–109,599 QPS。默认服务端在这档仍落后 Gin 约 0.27%，相对上轮也未见稳定提升。768 并发下默认服务端有一轮降到 76,911 QPS，该样本已保留。按 384 并发的 Gin 中位数，100 倍目标约需每秒 1,073 万次请求。

## 服务器 CPU 并行度

[原始记录](transport-cores.txt)中，固定 384 个长连接，客户端 GOMAXPROCS=12。使用[复用缓冲区的客户端](wire_test.go)，仍然每条连接仅有一个在途请求。5,282,803 个请求均通过校验。GOMAXPROCS 限制同时执行 Go 代码的并行度，没有绑核。

| 服务端 GOMAXPROCS | 默认 QPS | FastFlux QPS | Gin QPS | 默认 P99 | FastFlux P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 66,364 | 77,669 | 64,728 | 7.917 ms | 6.685 ms | 8.105 ms |
| 4 | 115,164 | 114,141 | 114,287 | 4.730 ms | 4.186 ms | 4.667 ms |
| 12 | 110,459 | 109,446 | 109,238 | 5.984 ms | 4.539 ms | 6.343 ms |

GOMAXPROCS=1 时 FastFlux 比 Gin 高 20.0%。调到 4 或 12 后差距缩小到 1% 左右。两个进程共享硬件，不能据此为生产环境指定统一的并行度。框架不会修改 GOMAXPROCS。

## HTTP/1.1 流水线

[第一组](transport-pipeline.txt) · [第二组](transport-pipeline2.txt) · [测试实现](isolated_test.go)

测试保持最多 384 个在途请求，每条连接一次写入指定数量的独立 GET，再按顺序收齐响应。批内使用不同的两位路径参数。三个实现使用同一客户端和相同的发送方式，每个响应必须与对应的请求匹配。QPS 按实际收到并校验的 HTTP 响应计数，P99 是整批完成时间。流水线深度和连接数同时变化，不宜把跨行差异全部归因于某一种优化。

| 连接数 | 每连接深度 | 默认 QPS | FastFlux QPS | Gin QPS | FastFlux / Gin | FastFlux 批次 P99 | Gin 批次 P99 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 384 | 1 | 110,025 | 110,000 | 109,461 | 1.005× | 4.610 ms | 6.485 ms |
| 24 | 16 | 271,350 | 1,104,654 | 275,961 | 4.00× | 1.480 ms | 3.751 ms |
| 6 | 64 | 245,470 | 1,314,470 | 253,151 | 5.19× | 0.862 ms | 2.539 ms |

共完成 45,136,770 次请求，失败批次为零。深度 64 时，FastFlux 六轮范围为 1,198,963–1,352,278 QPS，Gin 为 250,036–253,456 QPS。默认服务器在深度 16 和 64 时仍慢于 Gin。百万级数据要求客户端主动使用 HTTP/1.1 流水线，仅更换服务端不能获得相同效果。

## 瓶颈与改动

1. **客户端分配会影响尾延迟。** [单独的剖析轮次](transport-profile.txt)中，原客户端累计分配约 3,110 MiB，复用请求字节和响应缓冲区后约为 72 MiB。384 并发下 P99 从 13.867 ms 降到 6.275 ms，QPS 从 108,208 到 109,249。改变负载生成器的收益不能记到服务器上。
2. **每次请求都等响应时，网络读写占主要开销。** 更换客户端前后，服务端系统调用分别占 CPU 样本 72.79% 和 72.63%。[之前的服务端调用栈](trace-profiles.txt)显示热点集中在读和写。FastFlux 直接在 fasthttp 的请求回调内同步执行原生路由。当客户端连续发送请求时，传输层可以合并缓冲写入。普通 HTTP 客户端逐次等待时缺少这种机会。
3. **追踪也有开销。** 使用 `crypto/rand` 为各个 ChaCha8 流独立播种，最多生成 4,096 个 128 位 ID 后重新播种。上下文和响应头槽位合并分配，业务代码读取的 ID 与可变的响应头隔离。这些 ID 只用于关联日志。[处理器微基准](transport-handler.txt)中，小 JSON 每次从 5 次分配降为 4 次，仍为 112 B。并行耗时中位数从 95.27 降为 85.89 ns/op，Gin 为 84.69 ns/op。串行小 JSON 从 213.0 降为 201.3 ns/op，Gin 为 293.3 ns/op。静态路由为 134.0 ns/op，裸 Gin 为 37.78 ns/op。处理器微基准不包含网络。
4. **上线前按实际流量选型。** 在单独的负载机上分开测客户端与服务器 CPU，固定连接数、请求速率和 P99 上限，覆盖 TLS、签名校验和日志。仅当调用方和中间代理支持流水线、请求相互独立时才参考相应结果。慢请求会阻塞后续响应。

## 复测

在仓库根目录运行。设置 `OMNIFLUX_BASELINE` 可指定修改前保存的测试程序绝对路径。不设置时，普通 HTTP 测试还会输出 Reply 和 Plain 对照。

```bash
cd benchmarks
dir=$(mktemp -d)
export GOMAXPROCS=12
go test -c -o "$dir/run.test" .
for run in 1 2; do
  OMNIFLUX_FAST=1 OMNIFLUX_ISOLATED=1 "$dir/run.test" -test.run '^TestIsolated$' -test.v
  OMNIFLUX_PIPELINE=1 "$dir/run.test" -test.run '^TestPipeline$' -test.v
done
OMNIFLUX_TRANSPORT=1 OMNIFLUX_WIRE=1 "$dir/run.test" -test.run '^TestTransport$' -test.v
go test -run '^$' -bench '^BenchmarkConcurrentJSON$/^(OmniFlux|Gin)$' -count=5 -benchmem -benchtime=500ms
go test -run '^$' -bench '^BenchmarkRouter$/^(Static|JSON)$/^(OmniFlux|Gin)$' -count=3 -benchmem -benchtime=300ms
```
