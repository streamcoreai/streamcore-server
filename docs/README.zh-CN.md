[English](./README.md) | **简体中文**

# StreamCore 文档

| 页面 | 内容 |
|------|--------------|
| [快速开始](./quickstart.zh-CN.md) | 前置条件、Docker 与 TURN 端口、接入客户端、把自有后端接进对话、完全本地运行 |
| [能力清单](./capabilities.zh-CN.md) | 当前具备的能力、支持的端点、AI 集成 |
| [接入你自己的智能体](./bring-your-own-agent.zh-CN.md) | 把智能体留在自有技术栈中的五种方式，含 HTTP 智能体端点与 `llm.Client` 接口 |
| [智能体运行时](./agent-runtime.zh-CN.md) | 可选的内置智能体：插件、技能、RAG、文档入库 |
| [开发者智能体](./developer-agent.zh-CN.md) | 可选的 GitHub App 与 Codex 集成：CI 排查、隔离 worktree、需确认的 Pull Request |
| [服务商](./providers.zh-CN.md) | STT / LLM / TTS 选项、Grok 语音到语音、MiniMax、本地 VibeVoice |
| [配置](./configuration.zh-CN.md) | 完整带注释的 `config.toml` 参考 |
| [协议](./protocol.zh-CN.md) | WHIP 信令、DataChannel 事件、鉴权 |
| [会话钩子与嵌入](./session-hooks.zh-CN.md) | 按通话设置提示词、音色、插件与时长上限；用于计量的开始与结束事件；把服务器作为 Go 包导入 |
| [架构](./architecture.zh-CN.md) | 媒体流转、为什么用 Go、包结构 |
| [路线图 / TODO](./roadmap.zh-CN.md) | **尚未实现**部分的清单，按领域分组 |

部署到 Vultr（多区域）：[`infrastructure/vultr/instances`](../infrastructure/vultr/instances/)。部署到 AWS EC2：[`infrastructure/aws/ec2`](../infrastructure/aws/ec2/)。参与贡献：[CONTRIBUTING.md](../CONTRIBUTING.md)。安全：[SECURITY.md](../SECURITY.md)。
