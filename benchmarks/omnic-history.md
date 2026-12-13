# 历史测试，Omnic v0.1.1 切换性能报告

本报告记录从 Segment 切换到 [Omnic v0.1.1](https://github.com/herlanai/omnison/tree/v0.1.1) 时的历史结果。复测命令使用 [go.mod](go.mod) 当前固定的版本。对照为切换前保存的 OmniFlux + Segment v0.5.4 基准程序和默认 JSON 配置的 Gin v1.12.0。Apple M2 Max、macOS arm64、Go 1.27.5、GOMAXPROCS=12。两版使用相同的路由、请求体和响应校验，五轮轮换顺序，以下为中位数。

## 96 并发下的 HTTP 吞吐

本机 TCP 回环，客户端和服务端共享 CPU，HTTP/1.1 长连接，不启用访问日志、恢复中间件或 TLS。每项计时至少一秒。聊天请求发送 32 条消息，共 3,988 字节，解码到结构体后重新编码，检查状态码与完整响应。请求上限为 1 MiB。没有调用模型或数据库。

| 每秒成功请求 | Omnic | Segment | 相比 Segment | Gin | 相比 Gin |
| --- | ---: | ---: | ---: | ---: | ---: |
| 聊天 POST，共享池 | 48,233 | 45,166 | +6.8% | 32,516 | 1.48× |
| 聊天 POST，独立连接 | 50,949 | 45,383 | +12.3% | 38,631 | 1.32× |
| 小 JSON GET，共享池 | 96,502 | 93,757 | +2.9% | 96,585 | 1.00× |

[原始 HTTP 数据](omnic-http.txt)中的 previous 为 Segment，current 为 Omnic。共享池 POST 每次分配从 25,226 B 降到 23,819 B，含客户端和服务端。该组 Omnic 五轮范围是 42,133 至 49,178 QPS，Segment 是 42,306 至 46,713 QPS，部分重叠。独立连接的两组范围分别为 50,103 至 51,833 和 43,568 至 49,696 QPS。本机短测不能代替生产环境容量验证。小 JSON GET 与 Gin 接近，未达到 100 倍目标。

## JSON 与处理器耗时

[微基准原始数据](omnic-micro.txt)中的 pre-omnic 为旧版，omnic 为新版。单项 300 ms，聊天处理器 500 ms。小对象只有一个字符串 ID。聊天对象包含字符串、布尔值和消息结构体切片。本表不含网络。

| 每次操作 | Omnic | Segment | 耗时降低 | 分配次数，旧 → 新 |
| --- | ---: | ---: | ---: | ---: |
| 小对象编码 | 26.31 ns | 36.38 ns | 27.7% | 1 → 1 |
| 小对象解码 | 44.90 ns | 51.11 ns | 12.2% | 2 → 2 |
| 聊天编码 | 1.855 µs | 2.178 µs | 14.8% | 1 → 1 |
| 聊天解码 | 2.386 µs | 3.396 µs | 29.7% | 69 → 4 |
| 聊天处理器 | 4.196 µs | 5.240 µs | 19.9% | 11 → 10 |
| 单参数路由与小 JSON | 108.3 ns | 133.9 ns | 19.1% | 3 → 3 |

独立编解码调用 Marshal 和各库的严格解码接口。旧微基准直接使用 Segment.Parse，未启用框架内的小请求字符串共享和额外 UTF-8 校验。完整处理器包含这些优化、请求读取和输出缓冲复用。因此，69 到 4 的分配变化只适用于独立解码。实际聊天处理器每次分配从 6,897 B 降至 5,635 B。

Omnic 自行管理解码字符串的生命周期。框架直接传入临时读取缓冲区，省去额外复制和标签检查。结构体、切片的测试结果不能推及动态 Map 或自定义编解码方法，Omnic 对部分类型会使用标准库兼容路径。详见[接口与边界](../docs/architecture.md#json-编解码)。

## 长连接与尾延迟

[长连接原始记录](omnic-steady.txt)。使用独立连接，分批预热后同时发起小 JSON GET，每档三轮，每轮持续发起请求两秒。表中分别取每轮吞吐与每轮 P99 的中位数。所有档位均无失败请求。该测试和上面的共享池 GET 采用不同连接策略。

| 并发 | OmniFlux QPS | Gin QPS | OmniFlux P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: |
| 12 | 67,289 | 64,710 | 0.603 ms | 0.636 ms |
| 96 | 94,145 | 99,239 | 3.563 ms | 3.006 ms |
| 384 | 102,744 | 106,615 | 12.564 ms | 10.404 ms |
| 768 | 107,316 | 106,030 | 17.808 ms | 16.538 ms |

384 并发第一轮 OmniFlux 的 P99 达到 61.172 ms，768 并发单轮最高为 32.502 ms。高并发尾延迟有波动，当前测试没有隔离客户端和服务端，也未定位尖峰原因。这里只测试了复用连接，不能推出同时新建连接的成功率。

## 复测

从仓库根目录运行。compare.sh 交替运行当前程序和 Gin。若已保存旧版基准程序，可把它的路径作为第二个参数加入对照。历史结果使用切换前保存的二进制，当前源码中的编解码基准只依赖 Omnison 和标准库。

```bash
cd benchmarks
dir=$(mktemp -d)
go test -c -o "$dir/omnic.test"
sh compare.sh "$dir/omnic.test"
go test -run '^$' -bench '^BenchmarkJSON$' -cpu=12 -benchmem -count=5 -benchtime=300ms
go test -run '^$' -bench '^BenchmarkChatHandler$' -cpu=12 -benchmem -count=5 -benchtime=500ms
go test -run '^$' -bench '^BenchmarkRouter$/^JSON$/^OmniFlux$' -cpu=12 -benchmem -count=5 -benchtime=300ms
OMNIFLUX_LOAD=1 go test -run '^TestLoad$' -cpu=12 -count=1 -v
```

[聊天测试实现](chat_test.go) · [编解码基准](json_test.go) · [长连接测试](load_test.go) · [Segment、Sonic、路由和日志历史测试](segment-history.md) · [早期对照](history.md)
