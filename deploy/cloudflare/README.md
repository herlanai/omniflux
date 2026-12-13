# 把 OmniFlux 示例部署到 Cloudflare Workers 和 Containers

访问者通过一个 HTTPS 地址调用 Worker。Worker 检查演示令牌，再通过名为 `demo-v1` 的 Durable Object 把请求转给容器内的 Go 程序。容器使用仓库根目录的 [Dockerfile](../../Dockerfile)，运行 [examples/hello](../../examples/hello/main.go)，监听 `:8080`。无需重写 Go 路由。

这是单实例教学示例。先确认账号开通了 Workers Paid，并查阅 [Containers 计费](https://developers.cloudflare.com/containers/platform/pricing/)。本地开发使用 Docker Desktop、Node.js 24 和 Wrangler。Cloudflare 需要 Linux AMD64 镜像。

## 1. 准备环境

在 OmniFlux 仓库根目录运行以下命令。Docker Desktop 启动完成后，`docker version` 应能显示 Server 信息。

```bash
cd deploy/cloudflare
docker version
node --version
npx --yes wrangler@4.173.1 --version
```

首次使用时，在本目录创建一份只含演示令牌的本地文件。该文件已被本目录的 Git 忽略规则排除。部署时会将此文件内的所有值作为 Worker Secret 上传，请勿添加无关密钥。

```bash
(umask 077; test -f .dev.vars || printf 'DEMO_TOKEN=%s\n' "$(openssl rand -hex 32)" > .dev.vars)
```

## 2. 本地运行

```bash
npx --yes wrangler@4.173.1 dev
```

在另一个终端进入相同目录，按 Wrangler 显示的地址设置 BASE。首次构建会下载 Go 镜像和依赖。

```bash
cd deploy/cloudflare
TOKEN="$(sed -n 's/^DEMO_TOKEN=//p' .dev.vars)"
BASE=http://localhost:8787
curl -i "$BASE/readyz" -H "Authorization: Bearer $TOKEN"
curl -i "$BASE/v1/greet" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -H 'X-Trace-ID: demo-42' \
  -d '{"name":"Ada"}'
```

预期两个请求均为 HTTP 200。第二个返回 `{"message":"Hello, Ada!"}` 和响应头 `X-Trace-ID: demo-42`。省略追踪头时由 OmniFlux 自动生成。可以在容器日志搜索同一个 trace_id。

## 3. 发布

先停止本地 dev 进程，确认 [wrangler.jsonc](wrangler.jsonc) 的 `name` 在你的账号中没有被其他服务使用。若有重名，修改为新的名称。下列命令会登录并向所选账号发布 Worker 和容器，可能产生费用。

```bash
npx --yes wrangler@4.173.1 login
npx --yes wrangler@4.173.1 whoami
npx --yes wrangler@4.173.1 deploy --secrets-file .dev.vars
npx --yes wrangler@4.173.1 containers list
```

将第二步的 BASE 改为部署命令输出的完整 HTTPS 地址，重复两个 curl 请求。首次发布后容器可能需要几分钟才能就绪。若遇到 503，先检查 `/readyz`，不要自动重放有副作用的 POST。

## 4. 调用 MCP

MCP 客户端选择 Streamable HTTP，地址填 `$BASE/agent/mcp` 对应的实际 HTTPS URL。请求头 `Authorization` 填 `Bearer ` 加本地令牌。客户端连接后应能列出 `greet` 工具。Go 示例默认拒绝带 Origin 的请求，优先使用非浏览器客户端。

## 常见问题

- Docker 返回 `Bad response from Docker engine` 时，先启动或重启 Docker Desktop，检查当前 Docker context 和 `docker version`，再执行 dev 或 deploy。
- 如果 npm 在写入 `~/.npm/_cacache` 时报 `EACCES`，可以在当前终端执行 `export npm_config_cache="$(mktemp -d)"`，再重试 npx 命令。
- 未配置 DEMO_TOKEN 时 Worker 返回 503。令牌错误返回 401。入口会移除演示令牌，再转发业务请求。演示令牌只适合自测，正式业务应接入自己的身份验证和工具授权。
- 入口固定使用一个 lite 实例，空闲约两分钟后休眠。再次请求可能遇到冷启动。这种配置不提供多副本高可用。
- 当前容器关闭外网访问。若业务需要调用外部 API，请先规划出站访问，并为根目录 scratch 镜像提供所需的 CA 证书。示例本身不需要外网。
- 本例使用 durable_object 调度。发布新镜像后，已运行实例继续使用原来的镜像。可等待空闲休眠后重新请求，或将 [worker.mjs](worker.mjs) 中的固定名 demo-v1 改为 demo-v2 后重新发布。切换名字会创建独立实例，旧实例仍可能短暂计费。

[Cloudflare 官方部署指南](https://developers.cloudflare.com/containers/get-started/) · [本地开发](https://developers.cloudflare.com/containers/guides/local-dev/) · [调度和镜像更新](https://developers.cloudflare.com/containers/configuration/scheduling-policy/) · [Wrangler 命令](https://developers.cloudflare.com/workers/wrangler/commands/workers/)
