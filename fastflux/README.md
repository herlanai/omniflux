# FastFlux

[English](#run-the-example) · [简体中文](#运行示例)

FastFlux is an optional HTTP/1.1 transport for synchronous OmniFlux routes. It uses fasthttp v1.82.0 to handle connections and keeps the compiled OmniFlux router, `flux.Context`, native middleware, trace IDs and JSON codec. The default server still uses Go's `net/http`.

## Run the example

This module requires Go 1.26 or later. The current checkout links to the local OmniFlux module using `replace`. Run these commands from the repository root.

```bash
cd fastflux
go run ./example -addr 127.0.0.1:8080
```

In another terminal, run `curl -i http://127.0.0.1:8080/json/42`. Expect a JSON body of `{"id":"42"}` and an `X-Trace-Id` response header. The [example](example/main.go) handles shutdown signals.

```go
package main

import (
    "log"

    flux "github.com/herlanai/omniflux"
    "github.com/herlanai/omniflux/fastflux"
)

func main() {
    app := flux.Compile(
        flux.GET("/health", func(c flux.Context) flux.Reply {
            return flux.Text(200, "ok")
        }),
    )
    server := fastflux.New(app)
    server.MaxRequestBodySize = 1 << 20
    log.Fatal(server.ListenAndServe("127.0.0.1:8080"))
}
```

### Choosing the transport

- Use FastFlux for fully buffered responses on native routes, including `ServeJSON` and `AcceptJSON`. The server accepts HTTP/1.1 origin-form targets such as `/items/7?q=x`. The default request body limit is 1 MiB per request. Configure it before serving. The read and idle timeouts are 10 and 90 seconds.
- `fastflux.New` panics at startup if `app.NativeOnly()` is false. Keep the default server for `flux.HTTP`, files, fallbacks, standard HTTP layers (including `MaxBody` and `Capacity`), streaming, upgrades, trailers, HTTP/2 or MCP. In a mixed deployment, build separate services for separate listeners.
- The request context is canceled when the handler finishes. Use the default server if your application depends on cancellation when the client disconnects. Copy the fields you need before returning. Never retain the request or its body.
- FastFlux buffers responses and controls HTTP framing. It recovers handler panics with a 500. Requests rejected before routing receive a fresh trace ID. Do not enable request body streaming on this adapter.
- The largest measured gain required a client sending several independent GETs on one connection before waiting for responses. Ordinary clients sending one request at a time see much smaller differences. Check the [conditions and raw data](../benchmarks/transport.md).

## 运行示例

FastFlux 是可选的同步 HTTP/1.1 服务端，复用原生路由、中间件、`flux.Context`、追踪 ID 和 JSON 编解码。独立模块要求 Go 1.26 及以上，当前使用 `replace` 引用仓库内的框架代码。默认服务端仍使用 `net/http`。

在仓库根目录执行 `cd fastflux && go run ./example`，再从另一个终端执行 `curl -i http://127.0.0.1:8080/json/42`。响应包含 `X-Trace-Id` 和 `{"id":"42"}`。完整代码见[示例服务](example/main.go)。

- 适用于原生路由、原生中间件、`ServeJSON` 和 `AcceptJSON`。请求路径需使用 `/items/7?q=x` 这样的形式。请求体和响应均完整缓冲，默认请求体上限为 1 MiB，启动前可通过 `server.MaxRequestBodySize` 调整。读取和空闲超时分别为 10 秒和 90 秒。
- `app.NativeOnly()` 返回 false 时，`fastflux.New` 会在启动阶段触发 panic。使用 `flux.HTTP`、静态文件、Fallback、标准 HTTP 中间件（包括 `MaxBody` 和 `Capacity`）、MCP、SSE、HTTP/2、协议升级或 HTTP 尾部字段时请保留默认服务端。混用时可分开编译路由并监听不同端口。
- 请求上下文在处理器返回时取消。依赖客户端断线取消的业务请使用默认服务端。请求对象和请求体仅在处理器执行期间有效，后台任务所需信息请提前复制。请保持请求体流式读取关闭。
- 响应长度与传输编码由传输层控制。处理器 panic 会返回 500。路由前拒绝的请求会获得新追踪 ID。
- 最大的吞吐提升出现在客户端主动使用 HTTP/1.1 流水线的场景。每次等待响应后才发送下一个请求的普通客户端，收益小得多。详见[对比数据与复测方法](../benchmarks/transport.md)。
