**English** | [简体中文](./README.zh-CN.md)

# StreamCore documentation

| Page | What's in it |
|------|--------------|
| [Quick start](./quickstart.md) | Prerequisites, Docker and TURN ports, connecting a client, wiring your backend behind a tool call, fully-local setup |
| [Capabilities](./capabilities.md) | What the runtime does today, supported endpoints, AI integrations |
| [Bring your own agent](./bring-your-own-agent.md) | The five ways to keep the intelligence in your own stack, including the HTTP agent endpoint and the `llm.Client` interface |
| [Agent runtime](./agent-runtime.md) | Optional built-in agent: plugins, skills, RAG, document ingestion |
| [Developer agent](./developer-agent.md) | Optional GitHub App and Codex integrations: CI investigation, isolated worktrees, confirmation-gated pull requests |
| [Providers](./providers.md) | STT / LLM / TTS options, Grok speech-to-speech, MiniMax, local VibeVoice |
| [Configuration](./configuration.md) | Full annotated `config.toml` reference |
| [Protocol](./protocol.md) | WHIP signaling, DataChannel events, auth |
| [Session hooks and embedding](./session-hooks.md) | A prompt, voice, plugin set and time limit per call; start and end events for metering; importing the server as a Go package |
| [Load testing](./load-testing.md) | Measuring how many concurrent calls a server holds, and reading the results |
| [Architecture](./architecture.md) | Media flow, why Go, package layout |
| [Roadmap / TODO](./roadmap.md) | Checklist of what is **not** built yet, grouped by area |

Deploying on Vultr (multi-region): [`infrastructure/vultr/instances`](../infrastructure/vultr/instances/). Deploying on AWS EC2: [`infrastructure/aws/ec2`](../infrastructure/aws/ec2/). Contributing: [CONTRIBUTING.md](../CONTRIBUTING.md). Security: [SECURITY.md](../SECURITY.md).
