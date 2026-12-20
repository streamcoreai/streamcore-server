[English](./session-hooks.md) | **简体中文**

# 会话钩子与嵌入

开箱即用时，每位来电者面对的是同一个智能体：同一份提示词、同一个音色、同一组插件，都来自 `config.toml`。会话钩子让你自己的后端按每一通通话来决定这些内容，可以拒绝来电者，也能得知每通通话持续了多久。多租户产品需要的正是这些：每个客户一份提示词，每个套餐一个时长上限，每通通话一条用量记录。

使用方式有两种，效果相同。

| | 做法 | 适用场景 |
|---|---|---|
| [Webhook](#webhook) | 在 `config.toml` 里填两个 URL。使用官方二进制与 Docker 镜像，后端语言不限。 | 想要按会话定制行为，但不想写 Go。 |
| [嵌入](#在-go-中嵌入) | 导入 `streamcore` 包，在代码里设置钩子。 | 不想让每个会话多一次 HTTP 往返，想接入自己的知识库，或想在服务器上加自己的路由。 |

## Webhook

```toml
[hooks]
session_url = "https://api.example.com/streamcore/session"
events_url  = "https://api.example.com/streamcore/events"
api_key     = "a-long-random-string"   # 以 Authorization: Bearer <key> 发送
timeout_ms  = 3000
```

`api_key` 也可以由环境变量 `STREAMCORE_HOOKS_API_KEY` 提供。请在你这一侧校验它：这两个 URL 谁猜到都能访问。

### `session_url`：每个会话开始之前

每建立一个新会话，服务器会在应答来电者之前向这里 POST 一次。会话在连接断开后恢复，或进行 ICE 重启时，不会再次询问。

```json
{
  "resource_id": "user_8891",
  "claims": { "sub": "user_8891", "workspace": "acme", "exp": 1796464000 },
  "query": { "agent": ["front-desk"] },
  "client_ip": "198.51.100.4"
}
```

| 字段 | 含义 |
|---|---|
| `resource_id` | token 的 `sub` 声明，或来自受信任的服务端调用方（如 `sip-server`）的 `X-StreamCore-Resource-Id` 请求头。 |
| `claims` | 已验证 token 的全部声明。未设置 `server.jwt_secret` 时不存在。用 `server.jwt_secret` 自行签发 token，就能在这里带上任何你需要的信息。 |
| `query` | `POST /whip` 的查询字符串。它来自客户端，应视为一个请求，而不是任何事实的证明。 |
| `client_ip` | 来电者的地址，会参考 `X-Forwarded-For`。 |

以 `200` 和一个 JSON 对象作答。所有字段都是可选的，`{}` 表示完全按 `config.toml` 运行该会话。

```json
{
  "allow": true,
  "max_session_ms": 180000,
  "plugins": ["calendar"],
  "skills": ["booking"],
  "plugin_context": { "calendar": { "account": "acme", "token": "…" } },
  "metadata": { "workspace": "acme", "agent": "front-desk" },
  "config_toml": "[openai]\nsystem_prompt = \"You are the front desk at Luca's.\"\n\n[cartesia]\nvoice_id = \"…\""
}
```

| 字段 | 含义 |
|---|---|
| `allow` | `false` 表示拒绝来电者。省略即为允许。 |
| `status`、`message` | 与 `allow: false` 一起使用：客户端从 `POST /whip` 收到的 HTTP 状态码与响应体。默认 `403`。“分钟数用完”建议用 `402`，方便客户端区分两种情况。 |
| `max_session_ms` | 会话建立后经过这么长时间将其关闭。它、token 自带的时限和 `server.max_session_ms` 三者中最短的生效。 |
| `plugins` | 该会话可以使用的插件，按清单中的名称列出。省略表示全部；`[]` 表示没有任何工具。为未列出的插件编写的技能也会一并从提示词中去掉。 |
| `skills` | 加入该会话提示词的技能，按名称列出。省略表示全部。 |
| `plugin_context` | 该会话发给对应插件的每个请求都会带上它。见[插件与会话级上下文](#插件与会话级上下文)。 |
| `metadata` | 在下面的事件中原样返回给你。 |
| `config_toml` | 一段 `config.toml` 文本，只在这个会话中覆盖到服务器配置之上。未写出的键沿用服务器的值。 |

`config_toml` 使用与配置文件相同的键，因此[配置参考](./configuration.zh-CN.md)同样适用。有三点限制：

- `[server]` 一节会被忽略。地址、端口和密钥属于进程本身。
- `[plugins]`、`[hooks]` 和 `[debug]` 只在启动时读取一次，不能按会话设置。插件请用上面的 `plugins` 来选择。
- `cartesia.max_concurrency` 是进程级的限制，取服务器自身配置中的值。

未知的键会报错，而不是给出警告：否则提示词的键名一旦拼错，客户拿到的就是默认智能体，日志里却毫无痕迹。

**钩子失败时，来电者会被拒绝。** 超时、非 2xx 状态码、响应体不是 JSON，或 `config_toml` 校验不通过，都会以 `502` 应答来电者，原因只记录在服务器日志中。如果放行，通话会在错误的提示词下运行，并且不受你的限制约束。拒绝或失败都不会消耗一次性 token，客户端可以用手里的 token 重试。

### `events_url`：会话开始与结束时

```json
{
  "event": "session.ended",
  "session_id": "9d2f6c1e-…",
  "resource_id": "user_8891",
  "client_ip": "198.51.100.4",
  "query": { "agent": ["front-desk"] },
  "metadata": { "workspace": "acme", "agent": "front-desk" },
  "started_at": "2026-12-05T10:00:00Z",
  "ended_at": "2026-12-05T10:01:30Z",
  "duration_ms": 90000,
  "reason": "hangup"
}
```

`session.started` 在来电者得到应答后发送，字段相同，但没有 `ended_at`、`duration_ms` 和 `reason`。每个发送过 `session.started` 的会话都会发送一次 `session.ended`。

| `reason` | 会话结束的原因 |
|---|---|
| `hangup` | 客户端发送了 `DELETE`。 |
| `idle` | 客户端消失，且 `server.session_grace_ms` 已耗尽。`ended_at` 是连接丢失的时刻，而不是服务器放弃等待的时刻，因此宽限期不计入。 |
| `time_limit` | 达到了时长上限。 |
| `shutdown` | 服务器停止。 |

`duration_ms` 覆盖整个会话，包括掉线客户端重连期间的间隙。

事件由后台队列按顺序发送，接收方再慢也不会拖慢通话。POST 失败会重试两次。通常情况下是至少一次投递，但进程崩溃时不保证：正常关闭时服务器最多等待三秒让队列清空，被强制终止的进程会丢失队列中的内容。`session_id` 对每个会话唯一，请让你的处理逻辑对 `event` 加 `session_id` 幂等。如果据此计费，请对那些开始了却始终没有结束的会话进行对账。

## 在 Go 中嵌入

官方二进制只是包在 `streamcore` 包外面的几行代码，你自己的程序也可以是同样的几行，再加上钩子：

```go
package main

import (
    "context"
    "log"
    "net/http"
    "os/signal"
    "syscall"
    "time"

    "github.com/streamcoreai/streamcore-server/streamcore"
)

func main() {
    cfg, err := streamcore.LoadConfig("")
    if err != nil {
        log.Fatal(err)
    }

    srv, err := streamcore.New(cfg, streamcore.Options{
        Resolve: func(ctx context.Context, req streamcore.SessionRequest) (*streamcore.SessionSetup, error) {
            agent, err := lookUpAgent(ctx, req.Claims["agent"])
            if err != nil {
                return nil, err // 记入日志，来电者收到 502
            }
            if agent.MinutesLeft <= 0 {
                return nil, streamcore.Refuse(http.StatusPaymentRequired, "out of minutes")
            }

            session, err := cfg.Overlay(agent.ConfigTOML) // 或复制 cfg 后直接设置字段
            if err != nil {
                return nil, err
            }
            return &streamcore.SessionSetup{
                Config:     session,
                MaxSession: time.Duration(agent.MinutesLeft) * time.Minute,
                Plugins:    agent.Plugins,
                Knowledge:  agent.Knowledge, // 任何带 Search 方法的对象
                Metadata:   map[string]string{"workspace": agent.Workspace},
            }, nil
        },
        OnSessionEnd: func(info streamcore.SessionInfo, stats streamcore.SessionStats) {
            recordUsage(info.Metadata["workspace"], stats.Duration, stats.Reason)
        },
        Routes: func(mux *http.ServeMux) {
            mux.HandleFunc("/internal/reload", reloadHandler)
        },
    })
    if err != nil {
        log.Fatal(err)
    }

    ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
    defer stop()
    if err := srv.Run(ctx); err != nil {
        log.Fatal(err)
    }
}
```

各选项的作用：

| 选项 | 含义 |
|---|---|
| `Resolve` | `session_url` 的代码形式。返回 `nil` 表示按配置运行会话，返回 `streamcore.Refuse(status, message)` 表示拒绝来电者，返回其他错误则以 `502` 应答。设置后不会再调用 `hooks.session_url`。 |
| `OnSessionStart`、`OnSessionEnd` | `events_url` 的代码形式。它们在服务器自己的 goroutine 上运行，耗时的工作请交给别处。如果同时设置了 `hooks.events_url`，它仍然会收到事件。 |
| `Routes` | 在公开监听端口上添加处理器，与 `/whip`、`/token`、`/health`、`/version` 并列，并带有服务器的 CORS 响应头。 |
| `Build` | 在 `/version` 报告的版本、提交与日期。 |

`SessionSetup` 的字段与 webhook 的响应一致，只有两处不同。`Config` 是一个完整的 `*streamcore.Config`，而 webhook 接收的是文本：可以用 `cfg.Overlay(text)` 构造，也可以复制结构体后设置字段。`Knowledge` 会在该会话中替换服务器的 RAG 客户端，任何实现了 `Search(ctx, query, topK) ([]string, error)` 的对象都可以，每个客户由此拥有自己的文档。这一项没有 webhook 形式。

`streamcore.Config` 就是 `config.toml` 填充的那个结构，每项设置都是一个字段。`Server.Config()` 返回构建服务器时使用的那一份。

在 `go.mod` 中固定一个发布版本，升级时提升版本号，即可跟进上游：

```bash
go get github.com/streamcoreai/streamcore-server@latest
```

`streamcore` 包是受支持的接口。`internal/` 下的一切都可能在任何版本中变动。

## 插件与会话级上下文

一个插件是一个长期运行的进程，为服务器上的每通通话服务。`plugin_context`（或 `SessionSetup.PluginContext`）让这一个进程能为许多账户工作：服务器把该插件对应的条目附在它为该会话发出的每个请求上，与 `session_id` 并列。

```json
{
  "jsonrpc": "2.0",
  "id": 42,
  "method": "execute",
  "tool": "calendar.book",
  "session_id": "9d2f6c1e-…",
  "context": { "account": "acme", "token": "…" },
  "params": { "day": "tomorrow", "time": "19:00" }
}
```

对于为该插件提供了上下文的会话，`context` 会出现在 `execute` 和 `event` 请求中，其余情况下不存在，因此在它出现之前编写的插件不受影响。插件只能看到属于自己的那一条。

请把它当作凭据对待：不要写入日志，也不要在收到它的那次调用之后继续缓存，因为下一个会话可能属于另一个账户。
