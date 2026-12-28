<div align="center">

<img src="./assets/logo.png" alt="StreamCore" width="320" />

# StreamCore

### Realtime media infrastructure for AI-powered applications

**Talk to your AI over WebRTC — with interruption, streaming speech, and NAT traversal handled.**<br/>
One Go binary. Bring your own agent.

### [▶ Talk to it now at streamcore.ai](https://streamcore.ai)

No install, no signup — browser mic, and you can cut it off mid-sentence.

[![CI](https://github.com/streamcoreai/streamcore-server/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/streamcoreai/streamcore-server/actions/workflows/ci.yml)
[![Security](https://github.com/streamcoreai/streamcore-server/actions/workflows/security.yml/badge.svg?branch=main)](https://github.com/streamcoreai/streamcore-server/actions/workflows/security.yml)
[![Go](https://img.shields.io/github/go-mod/go-version/streamcoreai/streamcore-server?logo=go&logoColor=white)](./go.mod)
[![WHIP RFC 9725](https://img.shields.io/badge/WHIP-RFC%209725-6f42c1)](https://www.rfc-editor.org/rfc/rfc9725.html)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](./LICENSE)
[![Stars](https://img.shields.io/github/stars/streamcoreai/streamcore-server?logo=github&color=f5c518)](https://github.com/streamcoreai/streamcore-server/stargazers)
[![Discord](https://img.shields.io/badge/join%20us%20on-discord-5865F2?logo=discord&logoColor=white)](https://discord.gg/xKGFaGWawT)
[![Follow @jasonshen_](https://img.shields.io/badge/follow-%40jasonshen__-000000?logo=x&logoColor=white)](https://x.com/jasonshen_)

[**Live demo**](https://streamcore.ai) · [**Quick start**](#quick-start) · [**Docs**](./docs/) · [**SDKs**](#sdks-and-examples) · [**Roadmap**](./docs/roadmap.md) · [**Discord**](https://discord.gg/xKGFaGWawT) · [简体中文](./README.zh-CN.md)

</div>

---

Anyone can demo a voice agent. Then a real caller talks over it, pauses mid-sentence, dials in from behind a firewall that blocks UDP, or waits three seconds for the first word — and the demo stops being a product.

StreamCore is the layer that handles all of that. It owns the latency-sensitive media path between your users and your AI: **WebRTC transport, adaptive turn-taking, barge-in, streaming STT/LLM/TTS, NAT traversal, session state, and realtime events** — across browsers, phones, backends, telephony, and embedded devices.

What it deliberately does *not* own is your agent. Keep your prompts, tools, models, and business logic exactly where they are — [four supported ways](#bring-your-own-agent), no fork required.

Built with it: voice agents, realtime copilots, live translation, AI-hosted audio rooms, embedded voice devices, and phone applications.

## Demo

**[streamcore.ai](https://streamcore.ai) runs this repo.** Open it, hit *Start Conversation*, and interrupt the agent
while it is talking. Per-turn STT, LLM, and TTS latency is on screen while you do it.

<a href="https://streamcore.ai" target="_blank">
  <img src="https://cdn.loom.com/sessions/thumbnails/ee079aca75aa4fa1ba6a5e51302fbd56-e4ee3f1f1a14a51d.jpg" alt="Talk to the live demo at streamcore.ai" />
</a>

Prefer a recording? [Watch the walkthrough](https://www.loom.com/share/ee079aca75aa4fa1ba6a5e51302fbd56).

## Quick start

**Two terminals, five minutes, and you are talking to it.** Needs Go 1.25+ (or Docker) and API keys for an STT, LLM, and TTS provider. No keys? Run it [fully local](./docs/quickstart.md#fully-local-no-api-keys) with Ollama + VibeVoice.

```bash
cp config.toml.example config.toml   # add your provider credentials
go run .
```

The server listens on `:8080`; clients connect to `http://localhost:8080/whip`.

Then talk to it from a browser:

```bash
git clone https://github.com/streamcoreai/examples.git
cd examples/typescript && npm install && npm run dev
```

Open [http://localhost:3000](http://localhost:3000) and start talking.

Docker, TURN ports, and production notes: [Quick start guide](./docs/quickstart.md).

## What you get

| | |
|---|---|
| **Transport** | WebRTC audio over WHIP ([RFC 9725](https://www.rfc-editor.org/rfc/rfc9725.html)) — one HTTP POST, no signaling socket. Opus/RTP both ways |
| **Connectivity** | Built-in Pion STUN/TURN on UDP *and* TCP 3478 — no external coturn. A network handover or NAT rebind is recovered by ICE restart on the same session, so the conversation survives it |
| **Turn-taking** | Adaptive VAD that tracks each call's noise floor, plus a debounce that merges mid-sentence pauses into one turn |
| **Interruption** | Barge-in that ducks agent audio, filters backchannels ("mm-hm"), and cancels in-flight LLM and TTS on a confirmed interrupt. On paths with no echo cancellation, such as telephony, the threshold is bounded by what the agent just sent so it never interrupts itself |
| **Streaming** | Streaming STT → streaming LLM → chunk-streaming TTS, so audio starts before synthesis finishes |
| **Sessions & events** | Server-generated session IDs, multi-peer sessions, DataChannel events for transcript, response, state, and per-turn latency |
| **Reach** | Browser, mobile, backend, CLI, [SIP telephony](https://github.com/streamcoreai/sip-server), and [ESP32](https://github.com/streamcoreai/esp32) endpoints |

Full capability list: [Capabilities](./docs/capabilities.md).

## Performance

We profile the server end to end the way a caller hears it: a harness dials in over WebRTC, speaks recorded sentences, and times the agent's audio as it arrives. Same machine and providers before and after (Deepgram nova-3, gpt-4o-mini, Cartesia sonic-3), one Go process for every call. Figures are p50 / p90.

| | Before | Now |
|---|---|---|
| End of speech → first audio, 3 calls | 2,611 / 2,917 ms | **1,562 / 1,830 ms** |
| End of speech → first audio, 10 calls | 2,409 / 2,587 ms | **1,512 / 1,628 ms** |
| End of speech → first audio, 20 calls | 2,598 / 3,138 ms | **1,417 / 1,570 ms** |
| Slowest turn, 20 calls | 4,583 ms | **1,854 ms** |
| Connect → greeting heard | 1,973 / 1,987 ms | **1,441 / 1,473 ms** |
| "Stop." → agent silent | 975 ms | **818 ms** |
| "Actually, tell me about…" → agent silent | 1,731 ms | **851 ms** |
| Audio gaps over 200 ms, 20 calls | 5 | **0** |
| "Mm-hmm." while the agent talks | keeps talking | keeps talking |

With background conversation mixed under the caller (three other voices, no noise suppression):

| Background level | | End of speech → first audio | Paused sentences answered twice | Turns taken from the room |
|---|---|---|---|---|
| ~20 dB below the caller | Before | 3,982 / 5,945 ms | 5 of 9 | 11 |
| | Now | **1,566 / 1,818 ms** | **0 of 9** | **3** |
| ~10 dB below the caller | Before | 3,496 / 5,309 ms | 7 of 9 | 45 |
| | Now | **1,582 / 1,729 ms** | **0 of 9** | **7** |

Each call costs about 16 MB of memory and 2% of one CPU core. Your numbers will vary with the providers' latency on the day, which accounts for most of each turn.

## Not built yet

Listed so the table above stays honest — unticked items are real gaps today, not soon-shipping promises. Ticked ones shipped recently and stay listed for a release or two so you can see what moved:

- [x] **Session reconnection (server)** — a dropped connection recovers on the same session via ICE restart, so the conversation and the running pipeline survive it
- [x] **Client-driven reconnection** — the TypeScript, React Native, Go and Rust SDKs recover a network change automatically: ICE restart first, then a resume redial if the connection failed
- [x] **Session resume** — a drop past the point ICE restart can help is recovered by redialling with a single-use token, reattaching to the running conversation. Every SDK runs restart-then-resume as one ladder, so a backgrounded phone rejoins the same conversation
- [x] **Panic recovery** — a panic in one call's goroutines now ends that call alone: it recovers, logs the stack, and the session is reaped like any other ended call
- [x] **Session cap** — `server.max_sessions` bounds live sessions globally; past it, `POST /whip` returns 503 with `Retry-After`. Resumes are exempt
- [x] **Metered sessions** — `server.max_session_ms` ends a session a fixed time after it opens, and `POST /token` can issue tokens with their own limit or good for one session only. See [Protocol](./docs/protocol.md#metered-sessions)
- [x] **Session hooks and embedding** — a prompt, voice, plugin set and time limit per call, start and end events for metering, and the server importable as a Go package. See [Session hooks](docs/session-hooks.md)
- [x] **Env-var secrets** — every API key and secret can come from the environment (`OPENAI_API_KEY`, `STREAMCORE_JWT_SECRET`, …) instead of `config.toml`. See [Configuration](./docs/configuration.md#secrets-from-environment-variables)
- [x] **Metrics export** — [Prometheus metrics](./docs/configuration.md) on a separate listener with a Grafana dashboard
- [ ] **Structured logging** — `log.Printf` text today, no JSON logs carrying `session_id`
- [ ] **Versioned releases** — a Docker image ships to GHCR on each GitHub release, but no version in the binary and no tagged standalone binaries yet
- [ ] **Horizontal scaling** — sessions live in process memory, so the server is single-node; reconnection and resume need sticky routing or an external store to work behind a load balancer
- [x] **HTTP agent endpoint** — `llm.provider = "agent"` POSTs each turn to an agent you host in any language; replies stream back as speech
- [ ] **Persistent memory** — the built-in runtime forgets callers between sessions; BYO agents can already persist their own

Full TODO list, including ecosystem items: [Roadmap / TODO](./docs/roadmap.md). Want one of these? Say so in [Discord](https://discord.gg/xKGFaGWawT) — demand reorders the list.

## Bring your own agent

StreamCore starts one layer below prompt-and-tool frameworks: the media path. Your intelligence stays yours, five ways —

1. **Tool call** — plugins (Python/TS/JS) or native Go tools call into your existing backend
2. **Your agent** — set `llm.provider = "agent"` and each turn is POSTed to an HTTP endpoint you host, in any language
3. **Your models** — point `llm.provider = "ollama"` at any Ollama-compatible URL you run
4. **Your code** — implement one small Go interface; the whole media path works unchanged
5. **Built in** — or use StreamCore's optional agent runtime with tools, skills, RAG, and history

Details and code: [Bring your own agent](./docs/bring-your-own-agent.md) · [Agent runtime](./docs/agent-runtime.md).

Providers: Deepgram, AssemblyAI, OpenAI, Cartesia, ElevenLabs, MiniMax, Speechify, Telnyx, Ollama, Moonshine (local), VibeVoice (local), xAI Grok Voice (speech-to-speech), pgvector/Supabase for retrieval. See [Providers](./docs/providers.md).

OpenAI STT supports `whisper-1`, `gpt-4o-transcribe`, and `gpt-4o-mini-transcribe` through the independent `openai.stt_model` setting.

OpenAI TTS (`tts.provider = "openai"`) streams `gpt-4o-mini-tts` (or `tts-1` / `tts-1-hd`) through the independent `openai.tts_model` and `openai.tts_voice` settings, so one `[openai] api_key` can drive STT, LLM, and TTS together.

Telnyx STT fronts a dozen engines behind one key (`telnyx.transcription_engine`, default `Deepgram` so barge-in and live captions work out of the box); the in-house `Telnyx` engine is finals-only, so live captions show finals only and barge-in waits out the full backchannel window on VAD alone, and a startup log line says so.

## Documentation

| Page | What's in it |
|------|--------------|
| [Quick start](./docs/quickstart.md) | Docker, TURN ports, connecting a client, wiring your backend, fully-local setup |
| [Capabilities](./docs/capabilities.md) | What the runtime does today, endpoints, AI integrations |
| [Bring your own agent](./docs/bring-your-own-agent.md) | Five ways to own the intelligence, including the HTTP agent endpoint and the `llm.Client` interface |
| [Agent runtime](./docs/agent-runtime.md) | Plugins, skills, RAG, document ingestion |
| [Developer agent](./docs/developer-agent.md) | Optional GitHub App and Codex integrations: CI investigation, isolated worktrees, confirmation-gated pull requests |
| [Providers](./docs/providers.md) | Grok speech-to-speech, MiniMax, local Moonshine and VibeVoice, per-provider caveats |
| [Configuration](./docs/configuration.md) | Full annotated `config.toml` reference |
| [Protocol](./docs/protocol.md) | WHIP signaling, DataChannel events, auth |
| [Architecture](./docs/architecture.md) | Media flow, why Go, package layout |

## SDKs and examples

Connect from anywhere — every SDK speaks the same WHIP + DataChannel protocol:

[![npm](https://img.shields.io/npm/v/@streamcore/js-sdk?logo=npm&logoColor=white&label=%40streamcore%2Fjs-sdk)](https://github.com/streamcoreai/js-sdk)
[![PyPI](https://img.shields.io/pypi/v/streamcore?logo=pypi&logoColor=white&label=streamcore)](https://github.com/streamcoreai/python-sdk)
[![Go](https://pkg.go.dev/badge/github.com/streamcoreai/go-sdk.svg)](https://pkg.go.dev/github.com/streamcoreai/go-sdk)
[![crates.io](https://img.shields.io/crates/v/streamcore-rust-sdk?logo=rust&logoColor=white&label=streamcore-rust-sdk)](https://github.com/streamcoreai/rust-sdk)

React Native / Expo (`@streamcore/react-native-sdk`) is built but not yet published to npm.

Plugin SDKs: `@streamcore/plugin` and `streamcore-plugin` in [plugin-sdk](https://github.com/streamcoreai/plugin-sdk). Runnable browser, CLI, and TUI apps: [examples](https://github.com/streamcoreai/examples).

## Sponsors & Supporters

Credits from these companies keep the [live demo](https://streamcore.ai) free to try and StreamCore open source. Vultr is StreamCore's cloud infrastructure partner through the Vultr Open Source Credits Program.

<table align="center">
  <tr>
    <td align="center" width="34%">
      <a href="https://cartesia.ai">
        <picture>
          <source media="(prefers-color-scheme: dark)" srcset="./assets/sponsors/cartesia-startups-dark.svg" />
          <img src="./assets/sponsors/cartesia-startups-light.svg" alt="Cartesia Startups" height="22" />
        </picture>
      </a>
      <br /><sub>Text-to-speech</sub>
    </td>
    <td align="center" width="33%">
      <a href="https://deepgram.com">
        <picture>
          <source media="(prefers-color-scheme: dark)" srcset="./assets/sponsors/deepgram-dark.svg" />
          <img src="./assets/sponsors/deepgram-light.svg" alt="Deepgram" height="28" />
        </picture>
      </a>
      <br /><sub>Speech-to-text</sub>
    </td>
    <td align="center" width="33%">
      <a href="https://www.vultr.com">
        <picture>
          <source media="(prefers-color-scheme: dark)" srcset="./assets/sponsors/vultr-dark.svg" />
          <img src="./assets/sponsors/vultr-light.svg" alt="Vultr" height="44" />
        </picture>
      </a>
      <br /><sub>Cloud infrastructure partner</sub>
    </td>
  </tr>
</table>

Interested in sponsoring? Reach out for logo placement here and on the demo page.

## Contributing

Read [CONTRIBUTING.md](./CONTRIBUTING.md) first — it covers running the server locally, the four checks CI runs before you push, and the extra care the timing-sensitive media path needs. Good places to start: [`good first issue`](https://github.com/streamcoreai/streamcore-server/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22) and [`help wanted`](https://github.com/streamcoreai/streamcore-server/issues?q=is%3Aissue+is%3Aopen+label%3A%22help+wanted%22).

Client SDKs, the SIP bridge, examples, and the ESP32 firmware live in their own repos under [`streamcoreai`](https://github.com/streamcoreai) — send those changes there.

## Security

Found a vulnerability? Don't open a public issue — report it privately through the [Security tab](https://github.com/streamcoreai/streamcore-server/security/advisories/new). [SECURITY.md](./SECURITY.md) covers scope, response targets, and the settings that matter on a public address — JWT auth on `/whip` above all.

## Star history

<!--
  Live chart from star-history.com. GitHub restricted the stargazers API to repo
  admins/collaborators on 2026-06-30, so the chart renders only when a sealed
  (encrypted) GitHub token is supplied. If it ever shows "GitHub restricted access
  to star data", that token has expired or been revoked — regenerate it at
  https://star-history.com/#streamcoreai/streamcore-server&Date under "Show
  real-time chart on your README.md" and replace sealed_token in all three URLs.
-->
<a href="https://www.star-history.com/?type=date&repos=streamcoreai%2Fstreamcore-server">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/chart?repos=streamcoreai/streamcore-server&type=date&theme=dark&legend=top-left&sealed_token=Fe6rTffC730520Ua9jYN4AQoEmFMNIwEPzp19cmksSRM4GuvuYib6iu6TxRTv0k51n0-B9kO6FI-N9-pJH6WB8XGn4GH-gKnIz-ou7n3ctqiKQ3IO9LuBg" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/chart?repos=streamcoreai/streamcore-server&type=date&legend=top-left&sealed_token=Fe6rTffC730520Ua9jYN4AQoEmFMNIwEPzp19cmksSRM4GuvuYib6iu6TxRTv0k51n0-B9kO6FI-N9-pJH6WB8XGn4GH-gKnIz-ou7n3ctqiKQ3IO9LuBg" />
   <img alt="Star History Chart" src="https://api.star-history.com/chart?repos=streamcoreai/streamcore-server&type=date&legend=top-left&sealed_token=Fe6rTffC730520Ua9jYN4AQoEmFMNIwEPzp19cmksSRM4GuvuYib6iu6TxRTv0k51n0-B9kO6FI-N9-pJH6WB8XGn4GH-gKnIz-ou7n3ctqiKQ3IO9LuBg" />
 </picture>
</a>

## License

Apache 2.0. See [LICENSE](./LICENSE).
