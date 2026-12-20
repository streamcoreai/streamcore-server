**English** | [简体中文](./session-hooks.zh-CN.md)

# Session hooks and embedding

Out of the box every caller gets the same agent: one prompt, one voice, one set of plugins, from `config.toml`. Session hooks let a backend you run decide that per call, turn callers away, and hear how long each call lasted. That is what a multi-tenant product needs: a prompt per customer, a time limit per plan, a usage record per call.

There are two ways to use them. They do the same thing.

| | How | When |
|---|---|---|
| [Webhooks](#webhooks) | Two URLs in `config.toml`. The stock binary and Docker image, any backend language. | You want per-session behaviour without writing Go. |
| [Embedding](#embedding-in-go) | Import the `streamcore` package and set the hooks in code. | You want no HTTP hop per session, your own knowledge source, or extra routes on the server. |

## Webhooks

```toml
[hooks]
session_url = "https://api.example.com/streamcore/session"
events_url  = "https://api.example.com/streamcore/events"
api_key     = "a-long-random-string"   # sent as Authorization: Bearer <key>
timeout_ms  = 3000
```

`api_key` can also come from the `STREAMCORE_HOOKS_API_KEY` environment variable. Check it on your side: both URLs are reachable by anyone who can guess them.

### `session_url`: before each session

The server POSTs here once for every new session, before it answers the caller. It does not ask again when that session resumes after a dropped connection or restarts ICE.

```json
{
  "resource_id": "user_8891",
  "claims": { "sub": "user_8891", "workspace": "acme", "exp": 1796464000 },
  "query": { "agent": ["front-desk"] },
  "client_ip": "198.51.100.4"
}
```

| Field | Meaning |
|---|---|
| `resource_id` | The token's `sub` claim, or the `X-StreamCore-Resource-Id` header from a trusted server-side caller such as `sip-server`. |
| `claims` | Every claim of the verified token. Absent when `server.jwt_secret` is not set. Sign your own tokens with `server.jwt_secret` to carry whatever you need here. |
| `query` | The query string of the `POST /whip`. It comes from the client, so treat it as a request, not as proof of anything. |
| `client_ip` | The caller's address, honouring `X-Forwarded-For`. |

Answer `200` with a JSON object. Every field is optional, and `{}` runs the session exactly as `config.toml` describes.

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

| Field | Meaning |
|---|---|
| `allow` | `false` turns the caller away. Left out means yes. |
| `status`, `message` | With `allow: false`: the HTTP status and body the client gets from `POST /whip`. Defaults to `403`. Use `402` for "out of minutes" so your client can tell the two apart. |
| `max_session_ms` | Closes the session this long after it opens. The shortest of this, the token's own limit and `server.max_session_ms` applies. |
| `plugins` | The plugins this session may use, by manifest name. Left out means all of them; `[]` means no tools. Skills written for a plugin that is not listed are dropped from the prompt with it. |
| `skills` | The skills added to this session's prompt, by name. Left out means all of them. |
| `plugin_context` | Sent to the named plugin with every request it gets for this session. See [Plugins and per-session context](#plugins-and-per-session-context). |
| `metadata` | Returned to you unchanged in the events below. |
| `config_toml` | `config.toml` text laid over the server's configuration for this session only. Keys you leave out keep the server's values. |

`config_toml` uses the same keys as the config file, so the [configuration reference](./configuration.md) is the reference for it too. Three limits:

- The `[server]` section is ignored. The address, ports and secrets belong to the process.
- `[plugins]`, `[hooks]` and `[debug]` are read once at startup and are not per session. Choose plugins with `plugins` above.
- `cartesia.max_concurrency` is a process-wide limit and takes its value from the server's own config.

An unknown key is an error, not a warning: a typo in a prompt key would otherwise give a customer the default agent with nothing in the log.

**If the hook fails, the caller is refused.** A timeout, a non-2xx status, a body that is not JSON or a `config_toml` that does not validate all answer the caller with `502`, and the reason is logged on the server only. Letting the call through would run it on the wrong prompt and outside your limits. A refusal or a failure does not spend a single-use token, so the client can retry with the one it has.

### `events_url`: when a session starts and ends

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

`session.started` is sent once the caller has been answered and carries the same fields without `ended_at`, `duration_ms` and `reason`. `session.ended` is sent once for every session that got a `session.started`.

| `reason` | The session ended because |
|---|---|
| `hangup` | The client sent `DELETE`. |
| `idle` | The client vanished and `server.session_grace_ms` ran out. `ended_at` is when its connection was lost, not when the server gave up waiting, so the grace period is not counted. |
| `time_limit` | It reached its time limit. |
| `shutdown` | The server stopped. |

`duration_ms` covers the whole session, including any gap while a dropped client was reconnecting.

Events are posted in order from a background queue, so a slow receiver never delays a call. A failed POST is retried twice. Delivery is at-least-once in the ordinary case and not guaranteed across a crash: on a clean shutdown the server waits up to three seconds for the queue to empty, and a killed process loses what was queued. `session_id` is unique per session, so make your handler idempotent on `event` plus `session_id`. If you bill from these, reconcile sessions that started and never ended.

## Embedding in Go

The binary is a few lines around the `streamcore` package, and your own program can be the same few lines with hooks set:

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
                return nil, err // logged, caller gets 502
            }
            if agent.MinutesLeft <= 0 {
                return nil, streamcore.Refuse(http.StatusPaymentRequired, "out of minutes")
            }

            session, err := cfg.Overlay(agent.ConfigTOML) // or copy cfg and set fields
            if err != nil {
                return nil, err
            }
            return &streamcore.SessionSetup{
                Config:     session,
                MaxSession: time.Duration(agent.MinutesLeft) * time.Minute,
                Plugins:    agent.Plugins,
                Knowledge:  agent.Knowledge, // anything with a Search method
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

What the options do:

| Option | Meaning |
|---|---|
| `Resolve` | The code form of `session_url`. Return `nil` to run the session as configured, `streamcore.Refuse(status, message)` to turn the caller away, or any other error to answer `502`. When set, `hooks.session_url` is not called. |
| `OnSessionStart`, `OnSessionEnd` | The code form of `events_url`. They run on the server's goroutines, so hand off anything slow. If `hooks.events_url` is also set it still receives the events. |
| `Routes` | Adds handlers to the public listener, next to `/whip`, `/token`, `/health` and `/version`, with the server's CORS headers. |
| `Build` | Version, commit and date reported at `/version`. |

`SessionSetup` has the fields of the webhook reply, with two differences. `Config` is a whole `*streamcore.Config` where the webhook takes text: build it with `cfg.Overlay(text)`, or copy the struct and set fields. `Knowledge` replaces the server's RAG client for the session with anything that implements `Search(ctx, query, topK) ([]string, error)`, which is how each customer gets their own documents. There is no webhook form of that.

`streamcore.Config` is the same structure `config.toml` fills, so every setting is a field. `Server.Config()` returns the one the server was built with.

Track upstream by pinning a release in `go.mod` and bumping it:

```bash
go get github.com/streamcoreai/streamcore-server@latest
```

The `streamcore` package is the supported surface. Everything under `internal/` can change in any release.

## Plugins and per-session context

A plugin is one long-lived process serving every call on the server. `plugin_context` (or `SessionSetup.PluginContext`) is how that one process works for many accounts: the server attaches the plugin's entry to each request it sends for that session, next to `session_id`.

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

`context` is present on `execute` and `event` requests for a session that was given one for this plugin, and absent otherwise, so a plugin written before it existed is unaffected. A plugin only ever sees its own entry.

Treat it as a credential: do not log it, and do not cache it past the call it arrived with, since the next session may belong to a different account.
