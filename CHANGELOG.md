# Changelog

All notable changes to streamcore-server are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html)
for new release tags.

Breaking changes are marked with **BREAKING** so they are visible before an
upgrade. Before v1.0.0, a minor release may include breaking changes; patch
releases are limited to compatible fixes.

## [Unreleased]

### Added

- Versioned release automation publishing static Linux and macOS binaries,
  checksums, changelog-generated release notes, and GHCR image tags.
- `-version` / `--version` output stamped with the release tag, commit, and
  build date. Plain module builds fall back to Go build information and VCS
  metadata instead of reporting an empty version.

## [0.1.9] - 2026-11-27

### Added

- OpenAI speech provider support.
- Debug-listener coverage and DataChannel timing events in debug mode.

### Fixed

- Lint findings in the OpenAI TTS client.

## [0.1.8] - 2026-11-23

### Fixed

- Weather plugin packaging in the container image.
- Tone tags leaking into transcripts.

## [0.17] - 2026-11-23

### Added

- Telnyx streaming STT support.
- Finals-only STT capability signaling with `EmitsPartials`.
- Moonshine STT improvements and VibeVoice STT fixes.
- Turn-taking improvements.

### Fixed

- Debug server shutdown no longer consumes the media server shutdown budget.
- Public debug binds are rejected before the port is claimed.

## [0.1.6] - 2026-09-11

### Fixed

- Plugin package version compatibility.

## [0.1.5] - 2026-09-11

### Fixed

- Plugin package version compatibility.

## [0.1.4] - 2026-09-11

### Fixed

- Plugin SDK version compatibility.

## [0.1.3] - 2026-09-11

### Added

- Volcengine (Doubao) and Telnyx streaming TTS providers.
- Configurable OpenAI transcription models.
- Bounded barge-in behavior using a per-session outbound echo reference.

### Fixed

- A failing pprof listener no longer stops the media server.
- Ignored profiling rates now produce a warning.

## [0.1.2] - 2026-08-24

### Added

- Alibaba Cloud (DashScope) streaming TTS support.
- Internal pprof listener on a dedicated mux.

### Fixed

- Provider documentation and environment-based API key configuration.

## [0.1.1] - 2026-08-19

### Added

- Volcengine (Doubao) streaming STT support.
- Alibaba Cloud (DashScope) streaming STT support.

### Fixed

- Terminal punctuation now takes precedence over pronoun tails during turn
  buffering.

## [0.1.0] - 2026-08-14

### Added

- Initial public v0.1 release of the Go media runtime: WebRTC audio over WHIP,
  Opus/RTP media handling, voice activity detection, turn-taking, barge-in,
  session lifecycle management, and streaming STT/LLM/TTS orchestration.
- Bring-your-own-agent integration, resource identity propagation, and support
  for OpenAI-compatible endpoints.

## [0.0.9] - 2026-08-11

### Changed

- Upgraded Pion and migrated TURN support to v5.

[Unreleased]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.9...HEAD
[0.1.9]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.8...v0.1.9
[0.1.8]: https://github.com/streamcoreai/streamcore-server/compare/v0.17...v0.1.8
[0.17]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.6...v0.17
[0.1.6]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.5...v0.1.6
[0.1.5]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/streamcoreai/streamcore-server/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/streamcoreai/streamcore-server/compare/v0.0.9...v0.1.0
[0.0.9]: https://github.com/streamcoreai/streamcore-server/releases/tag/v0.0.9
