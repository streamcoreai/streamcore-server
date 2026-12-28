# Load testing

`loadtest/` measures how many concurrent calls a server holds. It starts a real server, calls it with real WebRTC clients that speak recorded speech, and reports what each number of calls cost.

```bash
cd loadtest
go run .
```

It needs Linux and Go, and no API keys. The default run takes about six minutes.

## How it works

- The server is built from this checkout and runs as its own process, so its CPU and memory do not include the callers'. Each step gets a fresh one.
- STT, LLM and TTS are mocks with a fixed delay each. They speak the protocols of the Moonshine sidecars and the [HTTP agent endpoint](./bring-your-own-agent.md), so the server runs its normal provider code.
- Every caller talks for 5 seconds, hears a 5 second reply, waits one second and starts again. Between turns it sends silence, as an open microphone does.
- A step's calls start spread over `-ramp`. Only turns that begin after it, within `-duration`, are counted.
- Each caller sends its own `X-Forwarded-For`, because `POST /whip` allows 30 new sessions per minute from one address.

| Flag | Default | |
|---|---|---|
| `-calls` | `5,25,50,100` | Concurrent calls in each step |
| `-duration` | `1m` | How long each step is measured |
| `-ramp` | `12s` | How long a step's calls take to start |
| `-reply` | `5s` | Length of each reply |
| `-stt-delay`, `-llm-delay`, `-tts-delay` | `300ms`, `300ms`, `150ms` | How long each mock takes to answer |
| `-server` | | Test this binary instead of building one |

## Reading the results

| Column | Meaning |
|---|---|
| connected | Calls that got through, out of `calls` |
| turns, failed | Questions asked, and those whose reply never came or stopped partway |
| p50, p95, p99 | Time from the end of the caller's speech to the first reply audio |
| gaps | Times a reply ran dry for a caller with a 60 ms jitter buffer |
| CPU cores | Cores the server kept busy, on average |
| RSS, goroutines | The server's peak |
| generator cores | The same as CPU cores, for the callers and mocks |

The time to first audio includes the mock delays and the server's own wait to be sure the caller has finished (`pipeline.turn_merge_ms`), so look at how it grows rather than at its size.

The last line names the highest step the server kept up with: every call connected, no turn failed, and p95 stayed within 20% of the first step. Start with a step the server handles easily, since the others are compared with it.

## What it does not measure

- Real providers. Their latency and rate limits come on top.
- The network. Callers and server share a machine, and so its CPU. If `CPU cores` and `generator cores` together come close to the number of CPUs, the callers are slowing the server down.
- Interruptions, plugins, RAG, TURN and speech-to-speech mode.
