# 历史数据，Go 1.25 与 Gin 1.11

[返回当前报告](README.md)

测试平台为 Apple M2 Max、darwin/arm64、Go 1.25.0、GOMAXPROCS=12。对照版本为 [Gin](https://github.com/gin-gonic/gin) v1.11.0。所有 HTTP 测试在同一进程内通过本机 TCP 回环运行，客户端与服务端共享 CPU。两边均使用 net/http，关闭默认日志和恢复中间件。当前数据不支持 100 倍并发目标。

## 聊天消息 POST（Sonic）

96 个并发客户端，每次发送 32 条消息共 3,988 字节。处理器解码到同一种 Go 结构体，重新编码返回。客户端逐字节核对每个响应。两端都限制请求体为 1 MiB。OmniFlux 使用 AcceptJSON 和 Sonic v1.15.0，Gin 使用默认 ShouldBindJSON 和 JSON。两个框架的默认校验和编解码实现有差异。此项包含 HTTP 客户端、网络、服务端处理和结果校验，未连接模型。

| 五轮中位数 | OmniFlux | Gin |
| --- | ---: | ---: |
| 吞吐 | 58,256 req/s | 35,198 req/s |
| 每次请求分配 | 184 次 | 195 次 |
| 每次请求分配字节数 | 52,499 B | 47,174 B |

在这项负载下，OmniFlux 的吞吐高约 65.5%，每次请求分配的总字节数更高。两端测试包含客户端开销。[Sonic 原始结果](sonic-chat-results.txt) · [测试代码](chat_test.go) · [历史 Segment 结果](chat-results.txt)。不同批次的结果受机器负载影响，不能将差值全部归因于 JSON 库。

## 小 JSON 的持续并发（历史 Segment 版本）

在 202 条路由中请求 GET /json/42，每个客户端使用一条独立 HTTP/1.1 长连接。预热阶段最多同时建立 16 条连接。全部就绪后所有客户端一起开始，每个客户端在上一个响应完成后立即发送下一次请求。每档三轮，每轮持续发起请求两秒，计时包含最后一批请求结束所需的时间。下表为每轮吞吐与每轮 P99 的中位数。P99 表示 99% 的成功请求在该时长内完成。

| 客户端 | OmniFlux req/s | Gin req/s | OmniFlux P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: |
| 12 | 65,662 | 66,471 | 0.619 ms | 0.613 ms |
| 96 | 99,994 | 99,600 | 2.915 ms | 2.938 ms |
| 384 | 109,170 | 102,594 | 9.836 ms | 11.710 ms |
| 768 | 103,208 | 102,983 | 17.537 ms | 18.100 ms |

所有稳态样本均无失败。768 并发时 OmniFlux 的单轮 P99 最高达到 32.004 ms。不同轮次吞吐区间有重叠。相同客户端数下的吞吐比无法用来推算最大并发连接数。生产容量还需要独立压测机、长时间运行和明确的延迟与失败率上限。[原始结果](load-results.txt) 和 [并发测试](load_test.go)。

## 突发建连（历史 Segment 版本）

首次尝试在共享连接池同时预热时，两边都出现失败，未记录具体错误。首次混合测试不纳入稳态统计。另用独立的 TestConnectBurst 同时发起新连接，每条连接只请求一次，关闭连接复用，超时三秒。三轮成功请求数如下。

| 同时发起的请求 | OmniFlux 三轮成功数 | Gin 三轮成功数 |
| ---: | --- | --- |
| 384 | 384 / 128 / 338 | 138 / 376 / 128 |
| 768 | 226 / 134 / 239 | 474 / 495 / 187 |

768 档合计成功 599/2,304 和 1,156/2,304。两端都有大量连接错误，记录的错误样本包含 TCP connection reset by peer。该测试也受本机 TCP 栈、监听队列和客户端调度影响，不能据此定位为框架路由问题。测试程序 PASS 仅表示完成采样，逐轮失败数见 [突发建连记录](burst-results.txt)。

## JSON 选型

[三轮微基准](json-results.txt) 直接处理内存中的相同数据。小对象为单个 ID，聊天对象为上述 32 条消息。各组启用 HTML 转义并拒绝未知字段，解码校验尾随数据。标准库用 Decoder，另两组使用完整字节切片 API。此表不含网络读写、请求体读取及启动预热。

| 中位耗时 | encoding/json | Sonic v1.15.0 | Segment v0.5.4 |
| --- | ---: | ---: | ---: |
| 小对象编码 | 61.67 ns | 229.1 ns | 35.98 ns |
| 小对象解码 | 416.5 ns | 210.7 ns | 54.72 ns |
| 聊天对象编码 | 4.397 µs | 5.927 µs | 2.058 µs |
| 聊天对象解码 | 23.910 µs | 5.255 µs | 3.122 µs |

当时框架选用 Sonic v1.15.0。Segment 在这组微基准中耗时更低，保留为独立基准模块中的对照组。[编解码配置](json_test.go)。

## 路由与短请求基线（历史 Segment 版本）

同一组 202 条路由，五轮中位数。前四项在内存中计时，前三项双方均为 0 allocs/op。最后两项使用 Go RunParallel 和共享客户端连接池，方法与上面的独立连接稳态测试不同。

| 场景 | OmniFlux | Gin |
| --- | ---: | ---: |
| 静态路由 | 30.43 ns | 37.20 ns |
| 单参数路由 | 45.58 ns | 50.44 ns |
| 双参数路由 | 94.08 ns | 48.29 ns |
| 单参数加 JSON | 163.1 ns | 180.6 ns |
| 回环 HTTP，12 并发 | 66,709 req/s | 66,054 req/s |
| 回环 HTTP，96 并发 | 97,657 req/s | 96,445 req/s |

双参数路由仍明显慢于 Gin。[测试代码](router_test.go) · [原始结果](results.txt) · [生产验收计划](../docs/architecture.md)

## 复现

在仓库根目录运行。当时的代码使用 Sonic，标注历史版本的表格只供对照。后两条命令需要本机允许大量临时连接。

```bash
cd benchmarks
go vet ./...
go test -run '^$' -bench '^BenchmarkJSON$' -benchtime=250ms -count=3 -cpu=12
go test -run '^$' -bench 'Benchmark(Router|Loopback)$' -benchmem -benchtime=1s -count=5 -cpu=12
go test -run '^$' -bench '^BenchmarkChatPOST$' -benchmem -benchtime=2s -count=5 -cpu=12
OMNIFLUX_LOAD=1 go test -v -run '^TestLoad$' -count=1 -cpu=12
OMNIFLUX_LOAD=1 go test -v -run '^TestConnectBurst$' -count=1 -cpu=12
```
