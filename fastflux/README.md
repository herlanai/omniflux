# FastFlux

[English](#run-the-example) · [简体中文](#运行示例)

FastFlux is an optional server for OmniFlux. It requires Go 1.26 or later. The module in this checkout uses a local replacement for OmniFlux. The core module keeps its standard library HTTP server and does not import fasthttp.

## Run the example

From the repository root, run `cd fastflux && go run ./example -mixed`. In another terminal, run `curl -i http://127.0.0.1:8080/json/42` and `curl -N http://127.0.0.1:8080/events`. The [example](example/main.go) serves JSON, three SSE events and a readiness probe at `/readyz`. Omit `-mixed` for native routes only.

```go
package main

import (
    "context"
    "log"
    "os"
    "os/signal"

    flux "github.com/herlanai/omniflux"
    "github.com/herlanai/omniflux/fastflux"
)

func main() {
    ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
    defer stop()
    srv := fastflux.NewServer(":8080")
    app := flux.Compile(
        flux.GET("/readyz", srv.Ready),
        flux.ServeJSON("/items/{id}", func(c flux.Context) string {
            return c.Path("id")
        }),
    )
    if err := srv.ListenAndServe(ctx, app); err != nil {
        log.Fatal(err)
    }
}
```

## Choosing a transport

Set `srv.Mode` before calling `ListenAndServe(ctx, handler)` or `Serve(ctx, listener, handler)`. The server chooses one transport for the listener. Cancellation marks the server unready, waits for `DrainDelay`, then drains requests for up to `ShutdownTimeout` (default 30 seconds). The application owns hijacked connections.

| Mode | Behavior |
| --- | --- |
| `fastflux.Auto` (default) | Uses fasthttp for a native-only compiled service on plain TCP with untouched HTTP settings. HTTP layers, `flux.HTTP`, files, fallbacks, MCP, outer wrappers, custom HTTP settings or a wrapped listener select the standard server for the entire service. |
| `fastflux.Standard` | Uses the default OmniFlux server. Select this even for native endpoints that rely on client disconnect cancellation, streaming uploads or standard HTTP semantics. Configure HTTP/2 on `srv.HTTP` or serve a TLS listener with ALPN. |
| `fastflux.FastHTTP` | Explicitly serves mixed HTTP/1.1 routes on plain TCP. Custom `srv.HTTP` settings other than the address and wrapped listeners are rejected. Use this for native JSON alongside HTTP handlers, files, SSE or WebSockets. |

On a mixed fasthttp listener, each request matches the compiled routing table independently. Native endpoints stay synchronous. HTTP routes and layers, fallbacks, upgrades and request trailers use the fasthttp HTTP adaptor. An outer HTTP wrapper puts every request through the adaptor. Call `http.NewResponseController(w).Flush()` for each SSE event. Adapted responses flush automatically above 32 KiB. The adapted path recovers panics and aborts committed responses.

Both fasthttp modes require HTTP/1.1 origin-form targets such as `/items/7?q=x`. They buffer uploads before routing, with a default 1 MiB limit, a 10 second read timeout and a 90 second idle timeout. `srv.MaxRequestBodySize` applies to fasthttp only. Use `flux.MaxBody` for a route limit independent of transport. Native-only Auto rejects upgrades and request trailers. Copy request data, including URL fields, before returning. Handler return cancels the request context. Do not rely on prompt disconnect cancellation under fasthttp. For long-lived MCP sessions and cancellable inference, prefer Standard or Auto with HTTP routes.

For HTTP/1.1 clients that pipeline independent requests, try `srv.WriteBufferSize = 16 << 10` before startup and measure throughput and tail latency. The default of zero uses fasthttp's 4 KiB buffer. A 16 KiB buffer costs up to 12 KiB more per active writer. It does not enable pipelining on the client, change the request size limits, or affect the standard server.

Managed fasthttp connections reuse an owned copy of an unchanged Host, User-Agent, Accept or Accept-Encoding value. Each slot holds at most 256 bytes. The server compares the current bytes on every request and keeps credentials, cookies, trace IDs, targets and bodies out of these slots.

The original `fastflux.New(app)` still returns a configurable `*fasthttp.Server` and rejects non-native services at startup. See the [handler and transport measurements](../benchmarks/dispatch.md) and [managed server comparison](../benchmarks/managed.md).

## 运行示例

在仓库根目录运行 `cd fastflux && go run ./example -mixed`。另开终端执行 `curl -i http://127.0.0.1:8080/json/42` 和 `curl -N http://127.0.0.1:8080/events`，可看到 JSON 和逐条到达的三条 SSE 事件。去掉 `-mixed` 就只注册原生路由。模块要求 Go 1.26 及以上。

已有应用可将 `flux.NewServer(addr)` 换成 `fastflux.NewServer(addr)`。继续使用 `srv.Ready`、`srv.DrainDelay`、`srv.ShutdownTimeout`、`srv.Serve` 和 `srv.ListenAndServe`。取消上下文时，服务先停止就绪，等候摘流，再等待在途请求完成。超时后关闭仍由服务持有的连接。接管后的 WebSocket 连接由应用管理。

| 启动前设置 | 引擎与适用场景 |
| --- | --- |
| `srv.Mode = fastflux.Auto`（默认） | 纯原生服务、普通 TCP 监听器、默认 HTTP 配置同时满足时走 fasthttp。加入标准 HTTP 中间件、文件、Fallback、MCP、外层包装，或使用自定义 HTTP 配置、TLS 等包装监听器时，整个服务走默认引擎。 |
| `srv.Mode = fastflux.Standard` | 强制使用默认引擎。依赖断线取消、流式上传或完整标准库行为时使用此模式。HTTP/2 需要配置协议或使用支持 ALPN 的 TLS 监听器。 |
| `srv.Mode = fastflux.FastHTTP` | 在同一个普通 TCP 端口混用原生接口和 HTTP 处理器。每次请求独立匹配路由。原生接口同步执行，标准 HTTP 路由、中间件、文件、Fallback、协议升级和请求尾部字段走适配器。包装整个服务会让全部请求经过适配器。除地址外，自定义 HTTP 配置和包装监听器会在启动时返回错误。 |

使用 fasthttp 时需发送 HTTP/1.1 请求，目标形式为 `/items/7?q=x`。上传会在路由前完整缓冲，默认上限 1 MiB，读超时 10 秒，空闲超时 90 秒。`srv.MaxRequestBodySize` 仅作用于 fasthttp，跨引擎的路由大小限制请使用 `flux.MaxBody`。纯原生 Auto 会拒绝协议升级和请求尾部字段。适配器对超过 32 KiB 的响应自动开始流式发送。SSE 每条事件请主动调用 `http.NewResponseController(w).Flush()`。

请求处理结束时上下文取消。不要在处理器返回后保留请求、URL 指针或请求体，异步任务需要的数据请提前复制。fasthttp 无法保证客户端断开时立即取消请求。长连接 MCP 和需要及时停止推理的接口建议走默认引擎。

若客户端和代理支持在同一条 HTTP/1.1 连接上连续发送多个独立请求，可在启动前设置 `srv.WriteBufferSize = 16 << 10`，实测吞吐和尾延迟。默认值零沿用 fasthttp 的 4 KiB 写缓冲。改为 16 KiB 后，每个活跃写入器额外占用约 12 KiB。这项设置不会让客户端自动使用流水线，也不改变请求大小限制或标准服务端行为。

受管的 fasthttp 连接对 Host、User-Agent、Accept 和 Accept-Encoding 逐次比较当前请求字节，内容相同时复用已有字符串。每项最多保留 256 字节。此机制不缓存授权头、Cookie、追踪 ID、请求目标或正文。

原有 `fastflux.New(app)` 仍返回 `*fasthttp.Server`，只接受纯原生服务。详见[处理器和网络实测](../benchmarks/dispatch.md)和[新旧入口对照压测](../benchmarks/managed.md)。
