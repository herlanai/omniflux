# 历史数据，Segment 与 Sonic 对比

这是切换 Omnic 前的快照，文中的当前版本指 Segment v0.5.4。历史复测命令对应当时的源码。[查看 Omnic 测试](README.md)

Apple M2 Max，macOS arm64，Go 1.27.5，GOMAXPROCS=12。两端使用 net/http，Gin v1.12.0 使用发布模式。除日志专项外都不启用访问日志和恢复中间件。HTTP/1.1 客户端与服务端在同一进程内共享 CPU，走本机 TCP 回环，不含 TLS、模型推理或数据库。

**当前版本在聊天 POST 上达到默认 Gin 的 1.29 至 1.34 倍，小 JSON GET 基本持平。未达到 100 倍。** 若目标是此机共享池下的聊天吞吐，100 倍要求达到 3,602,900 QPS，约为当前 75 倍。

## 96 并发下的端到端吞吐

五轮交替顺序，单项计时至少一秒，表中为每秒成功请求数的中位数。每次检查状态与完整响应。两端聊天请求均限制为 1 MiB，发送 32 条消息共 3,988 字节，反序列化为相同类型后完整编码返回。OmniFlux 使用 AcceptJSON，Gin 使用 ShouldBindJSON 和 JSON，双方输入校验策略不同。

| 场景 | OmniFlux 现版 Segment | OmniFlux 原 Sonic | 默认 Gin |
| --- | ---: | ---: | ---: |
| 聊天 POST，共享连接池 | 48,126 | 61,295 | 36,029 |
| 聊天 POST，每个工作协程独立连接 | 51,183 | 60,473 | 39,678 |
| 小 JSON GET，共享连接池 | 98,241 | 103,146 | 98,046 |

[最终五轮数据](final-http.txt)中 current 为当前代码，previous 为相同测试代码下临时恢复的旧编解码实现。主模块和所有 Go 源码已移除 Sonic。独立压测模块的 go.mod 和 go.sum 仍由 Go 根据 Gin 的可选构建依赖保留间接条目。原版[双方均使用 Sonic 的补充测试](sonic-both.txt)中，聊天 POST 为 60,110 和 59,030 QPS，说明默认 JSON 配置对框架比较有很大影响。

共享池 POST 每次总分配从 27,850 B 下降到 25,293 B，吞吐却下降 21.5%。换用独立连接后，降幅仍有 15.4%。第一轮[共享池](segment-http.txt)与[独立连接](dedicated.txt)结果方向一致。把已知长度写进 Content-Length 也未改善吞吐，未保留这项改动。

[CPU 和锁剖析](profiles.txt)显示，Segment 版共享池 POST 的 syscall.rawsyscalln 占 CPU 样本约 76.8%，客户端 Transport.tryPutIdleConn 占采样锁等待约 64.5%。两者分母不同，不能相加。采样包含客户端、服务端、操作系统及调度，无法据此认定服务端耗时比例。独立连接复测也有下降，目前未定位到能解释全部回退的单一原因。生产容量验收仍需独立压测机和真实流量分布。

## JSON 与路由

[切换前使用同一工具链的三轮微基准](codecs.txt)，每项至少 250 ms。两端保留 HTML 转义与未知字段检查。Sonic 开启 CopyString 和 ValidateString。Segment 使用默认复制与 Parse，额外检查剩余输入。这里不计网络、读取请求和框架额外的 UTF-8 检查。

| 中位耗时 | Segment v0.5.4 | Sonic v1.16.0 | 加速比 |
| --- | ---: | ---: | ---: |
| 小对象编码 | 36.47 ns | 237.8 ns | 6.52× |
| 小对象解码 | 51.40 ns | 207.1 ns | 4.03× |
| 聊天编码 | 2.151 µs | 6.501 µs | 3.02× |
| 聊天解码 | 3.338 µs | 5.676 µs | 1.70× |

[Segment 实现说明](https://github.com/segmentio/encoding/blob/v0.5.4/json/README.md)描述了缓存类型处理逻辑、用指针运算减少反射的策略。这组消息字段固定，字符串以无需转义的 ASCII 为主。聊天编码每次只分配一次，Sonic 为两次。[Sonic](https://github.com/bytedance/sonic) 利用 JIT 与 SIMD，但旧版本处理器的 CPU 采样仍有约 15.5% 落在 UTF-8 校验，编码执行和解析各约 10.9%。这些数据支持针对该输入做选择，不能推断对任意 CPU、中文长文本和动态对象都快两倍。

[单独测处理器](final-handler.txt)时，现版耗时 5.189 µs，每次 6,896 B、11 次分配。[旧代码对照](comparison.txt)中 updated 代表只升级依赖的版本，耗时 13.646 µs、24,225 B、80 次分配。引入缓冲复用与字符串共享后的 optimized 为 11.298 µs、7,974 B、13 次分配。现版额外处理 omitzero 标签，详见[兼容性说明](../docs/architecture.md#json-编解码)。

[路由微基准](final-router.txt)使用 202 条路由，三轮每项 300 ms，不含网络。静态、单参数、双参数双方均为零堆分配。最初的双参数路径中，查找分隔符占 CPU 样本约 24.5%。本轮加入长度预筛选、常用方法直接索引和单字面量直接比较。双参数仍有改进空间。

| 路由 | 优化前 | 当前版本 | Gin |
| --- | ---: | ---: | ---: |
| 静态 | 27.89 ns | 18.13 ns | 38.41 ns |
| 单参数 | 43.40 ns | 26.35 ns | 49.90 ns |
| 双参数 | 88.25 ns | 47.49 ns | 45.11 ns |
| 单参数与小 JSON | 370.8 ns | 131.2 ns | 288.4 ns |

## 访问日志

[基准实现](log_test.go)与[完整日志结果](final-log.txt)。对 GET /users/42 返回 204，每个请求实际构造一条日志，无采样和跳过。各组使用同一种输出目标。下表是三轮中位数，单位为 ns/op，数值越小越好。并发项用总时间除以总操作数，表示吞吐成本。它不代表单个请求的延迟。

| 输出目标 | GOMAXPROCS | fluxlog | slog JSON | Gin 默认文本 | Gin 耗时 ÷ fluxlog 耗时 |
| --- | ---: | ---: | ---: | ---: | ---: |
| io.Discard | 1 | 291.0 | 886.9 | 999.7 | 3.44× |
| io.Discard | 12 | 42.38 | 279.2 | 207.2 | 4.89× |
| 逐条写 /dev/null | 1 | 1,486 | 2,075 | 2,269 | 1.53× |
| 逐条写 /dev/null | 12 | 2,186 | 2,688 | 2,870 | 1.31× |
| 64 KiB 缓冲写 /dev/null | 1 | 310.5 | 973.1 | 1,020 | 3.29× |
| 64 KiB 缓冲写 /dev/null | 12 | 381.5 | 747.9 | 527.5 | 1.38× |

fluxlog、标准 slog JSON 和 Gin 分别为每次 0、1、10 次堆分配。fluxlog 用 zerolog 直接写结构化字段，记录路由模板。[Gin 默认日志](https://github.com/gin-gonic/gin/blob/v1.12.0/logger.go)还会解析客户端 IP、格式化实际路径与文本。输出字段和字节数不同。io.Discard 衡量路由、计时和日志处理，/dev/null 加入系统调用，批量测试包含末尾 Flush。三者都不模拟磁盘持久化或日志采集服务。批量输出有延迟和崩溃时丢失尾部记录的风险。

## 长连接与同时建连

[稳态结果](segment-steady.txt)使用独立长连接，最多同时预热 16 条，所有客户端就绪后连续请求小 JSON 两秒，三轮均无失败。下表给出每轮吞吐和每轮 P99 的中位数。测量在加入 omitzero 兼容判断前进行。

| 并发 | OmniFlux QPS | Gin QPS | OmniFlux P99 | Gin P99 |
| ---: | ---: | ---: | ---: | ---: |
| 12 | 69,082 | 69,325 | 0.570 ms | 0.569 ms |
| 96 | 101,364 | 100,982 | 2.889 ms | 2.801 ms |
| 384 | 107,781 | 108,157 | 8.672 ms | 8.789 ms |
| 768 | 107,249 | 107,489 | 14.755 ms | 15.181 ms |

[突发测试](segment-burst.txt)禁用连接复用。384 档三轮成功数为 906/1,152 和 918/1,152。768 档为 1,549/2,304 和 1,068/2,304。双方都出现 TCP 连接重置，短测波动很大。测试 PASS 表示采样完成，不能据此认定已满足高可用要求。需要在目标环境检查监听队列、连接错误和客户端资源。

## 复测

从仓库根目录执行。交替脚本的第二个参数可选，用于传入先前保存且支持相同基准的二进制。当前源码的编解码测试只比较 Segment 和标准库。

```bash
cd benchmarks
dir=$(mktemp -d)
go test -c -o "$dir/current.test"
sh compare.sh "$dir/current.test"
go test -run '^$' -bench '^BenchmarkAccess$' -benchmem -cpu=1,12 -benchtime=300ms -count=3
go test -run '^$' -bench '^BenchmarkRouter$' -benchmem -cpu=12 -benchtime=300ms -count=3
go test -run '^$' -bench '^BenchmarkChatHandler$' -benchmem -cpu=12 -benchtime=500ms -count=5
go test -run '^$' -bench '^BenchmarkJSON$' -benchmem -cpu=12 -benchtime=250ms -count=3
OMNIFLUX_LOAD=1 go test -v -run '^TestLoad$' -count=1 -cpu=12
OMNIFLUX_LOAD=1 go test -v -run '^TestConnectBurst$' -count=1 -cpu=12
"$dir/current.test" -test.run '^$' -test.bench '^BenchmarkChatPOST$/^OmniFlux$' -test.cpu=12 -test.benchtime=4s -test.cpuprofile "$dir/cpu" -test.mutexprofile "$dir/mutex"
go tool pprof -top "$dir/current.test" "$dir/cpu"
go tool pprof -top -cum "$dir/current.test" "$dir/mutex"
```

[历史数据](history.md) · [此前路由](gin-router.txt) · [此前稳态](steady.txt) · [此前突发](burst.txt) · [日志优化前](logging.txt) · [生产验收](../docs/architecture.md)
