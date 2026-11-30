# Agent Call

Agent Call lets any program — an agent like Hermes, a cron job, a script — call
your iPhone. The phone rings with the **native incoming-call screen** (PushKit +
CallKit, works on the lock screen). When you answer, Agent Call speaks a message,
listens to your answer and hands the result (text or audio) back to the caller.

Agent Call has no LLM inside. It only makes the call; the caller decides what to
say and whether to keep talking.

```
caller ──REST / MCP / CLI──▶ agentcall serve ──APNs VoIP push──▶ iPhone (CallKit)
                                  ▲                                │
                                  └──────── WebSocket audio ◀──────┘
                     STT / TTS: any OpenAI-compatible endpoint (local speaches, OpenAI, Groq…)
```

Full spec: [`plan.md`](plan.md). Choices made while building: [`docs/decisions.md`](docs/decisions.md).

## Repository layout

| Path | What |
|---|---|
| `api/` | Contracts every component follows: [`openapi.yaml`](api/openapi.yaml) (REST), [`media-protocol.md`](api/media-protocol.md) (call audio WebSocket), [`push-payload.md`](api/push-payload.md) (VoIP push) |
| `server/` | Go module: one `agentcall` binary = server, CLI, MCP server, test tools |
| `ios/` | iPhone app (SwiftUI, PushKit, CallKit, AVAudioEngine), generated with XcodeGen |
| `tools/` | `send_voip.sh` (curl-only VoIP push), `gen_earcons.sh` (synthesizes every app sound with ffmpeg) |
| `docs/` | Decisions, iOS setup + manual test checklists, M0 results, Hermes setup |
| `android/` | (later) an Android client would follow the same `api/` contracts |

## Modes

| mode | what happens | ends |
|---|---|---|
| `announce` | speaks the message (optionally waits for "any speech or press 1" with `ack`) | hangs up by itself |
| `voice` | speaks, beeps, records your answer → `audio_url` | hangs up by itself |
| `text` | speaks, beeps, records, plays a "processing" sound, transcribes → `text` | hangs up by itself |
| `converse` | like `text`, then waits for the caller's next turn (`POST /v1/calls/{id}/turn`) | caller hangs up, you hang up, or the caller is silent for `caller_timeout_s` |

## Quick start

### 1. Server

```bash
cp config.example.yaml config.yaml          # edit apns.*, api_keys, providers
cp .env.example .env                        # set AGENTCALL_SERVER_SECRET=$(openssl rand -hex 32)
mkdir -p secrets && cp ~/Downloads/AuthKey_XXXXXXXXXX.p8 secrets/
docker compose up -d                        # agentcall + speaches (local Whisper/Kokoro)
```

Without Docker: `cd server && go build -o bin/agentcall ./cmd/agentcall && AGENTCALL_SERVER_SECRET=… bin/agentcall serve --config ../config.yaml`.

The phone must reach the server over **HTTPS/WSS** (Caddy, Cloudflare Tunnel…), also from mobile data:
`/v1/media/*` and `/v1/devices/*` must be public; the rest can stay on your LAN.

Create an API key for each caller:

```bash
agentcall apikey new --name hermes   # prints the key once + the line for config.yaml
```

### 2. iPhone app

See [`docs/ios-setup.md`](docs/ios-setup.md): `cd ios && xcodegen generate`, open in Xcode or build from the command line, install on the phone.

### 3. Pair

```bash
export AGENTCALL_URL=https://agentcall.example.com AGENTCALL_API_KEY=rk_…
agentcall device pair --name sam-iphone   # prints a QR code — scan it with the iPhone camera
```

### 4. Call

```bash
agentcall call --say "九點有會議，要延後嗎？" --expect text
agentcall call --say "起床了！" --expect ack --urgent
```

Exit codes: `0` answered, `2` missed, `3` declined, `1` error.

## Call an agent from the phone

Tap 「打給 Hermes」 in the app (or Hermes in iPhone Recents) to talk to an
agent: your speech goes to its OpenAI-compatible chat endpoint and its answer
is spoken back. Setup: [`docs/hermes.md`](docs/hermes.md#2-you-call-hermes).

## Use from an agent (MCP)

`agentcall mcp` is a stdio MCP server with tools `call_user`, `call_turn`, `call_hangup`, `call_status`;
the server also serves the same tools at `/mcp` (streamable HTTP, API key as bearer token).
Hermes setup (MCP + skill in `integrations/hermes/`): [`docs/hermes.md`](docs/hermes.md).

## Development

```bash
cd server && go test -race ./...     # unit tests + end-to-end tests (fake APNs + fake phone, no iPhone needed)
agentcall serve --config …              # with apns.driver: fake, then:
agentcall fake-device --server http://localhost:8080 --device-id d_… --secret ds_… --mic in.wav --out got.wav
```

M0 (does it ring?) before any server exists: `tools/send_voip.sh --token <hex from the app>` or `agentcall test-push --token <hex>`.

## License

Apache-2.0
