# Decisions log

Choices made while building that `plan.md` did not spell out, and every place
where the build differs from `plan.md`. Newest milestone at the bottom.

## Repo and naming

| # | Decision | Why |
|---|---|---|
| D1 | One repo (`agent-call`) with `server/`, `ios/`, `api/`, `tools/`, `docs/`; a future Android app goes in `android/`. | Sam wants iPhone + backend now and maybe Android later. `api/` holds the contracts every client follows (`openapi.yaml`, `media-protocol.md`, `push-payload.md`), so an Android client needs no server change except a push driver. |
| D2 | Product name **Agent Call** (Sam, 2026-12-01); it replaces the working name `ringme` from `plan.md` everywhere except `plan.md` itself. Identifiers: CLI/binary `agentcall`, bundle id `tw.smashit.agentcall`, Xcode project/target `AgentCall`, URL scheme `agentcall://`, env vars `AGENTCALL_*`, push payload key `agentcall`, webhook header `X-AgentCall-Signature`, metrics prefix `agentcall_`. Team `8394H9L6SY`. Bundle id and team live in `ios/Config/Base.xcconfig` (override in a gitignored `Local.xcconfig`). | Renamed before the App ID was registered or anything was deployed, so nothing outside the repo had to change. |
| D3 | Go 1.26 (`go.mod`). | `modernc.org/sqlite` and the MCP SDK require it. |

## Server

| # | Decision | Why |
|---|---|---|
| D10 | APNs is a ~200-line `net/http` client (`internal/apns`), not `sideshow/apns2`. | We only need token auth, five headers and error mapping. Own code keeps the JWT testable (`go test ./internal/apns`) and drops a dependency. `sideshow/apns2` stays allowed if we ever need more. |
| D11 | Push sits behind `push.Pusher` with drivers `real` (APNs), `log`, `fake`. Devices have a `platform` column (`ios` now). | An Android/FCM driver later is one more `Pusher`. |
| D12 | New endpoint `POST /v1/devices/pair-codes` (API key). `agentcall device pair` calls it instead of opening the database. New dependency `rsc.io/qr` for the terminal QR code. | The CLI then works from any machine and inside Docker. `rsc.io/qr` is tiny and has no dependencies. |
| D13 | `pair_url` also carries `name`. Pairing with a name that already exists replaces that device (new id and secret). | Reinstalling the app or switching Debug/Release needs a re-pair; the old row would only cause `device_busy` confusion. |
| D14 | New endpoint `GET /v1/devices/{id}` (API key or that device's secret). | The app's status screen shows what the server knows. |
| D15 | `TurnResult.error` (optional string) added. | Partial failures (STT down, TTS failed for a later sentence, recording write failed) need to reach the caller without inventing new result kinds. |
| D16 | `POST /v1/calls?wait=true`: `converse` returns at the first turn result; other modes return when the call has ended (result + `end_reason` together). | For one-shot modes the caller wants the final answer including how the call ended; the extra wait is only the goodbye. |
| D17 | Listening is timed by received audio frames (20 ms each), not by wall clock. A separate guard ends listening after 6 s with no audio frames at all. | Network jitter cannot cut a sentence short, and tests can run without real-time sleeps on the server. |
| D18 | Turn 1's `say` is rendered before the first push. TTS failure there returns `502 tts_failed` from `POST /v1/calls`. Later turns stream sentence by sentence. | The audio is ready the moment the user answers, and a broken TTS fails loudly before the phone rings. |
| D19 | Energy VAD only; `silero` is a `TODO(v2)`. The noise floor uses the 20th percentile instead of a strict minimum (rises at most 3 dB/s). | A strict minimum made one digital-silence frame turn steady noise into "speech" forever. Silero needs onnxruntime/cgo; not needed for any v1 acceptance test. |
| D20 | If the phone's socket drops mid-call it has 15 s to reconnect (`hello{state:"active"}`); the server then restarts the current turn from its `say`. More than 3 restarts or no reconnect → `end_reason: error`. | Simplest behavior that is never confusing: the user hears the question again. |
| D21 | A `hello` for the wrong attempt gets `ring_cancel{reason:"stale_attempt"}`; a late answer between attempts gets `hangup{reason:"missed"}`. | Plan §5.1: answers after the grace period are not accepted. |
| D22 | `#` skips playback only when a listen follows. Other digits pressed during playback become the turn's answer (`kind: dtmf`) without listening. | IVR-like; makes "press 1 to confirm" work while the message is still playing. |
| D23 | `announce` + `ack` only detects speech (no STT). Repeats reuse turn 1's row and audio. | "Any speech or 1 confirms" needs no transcript; replaying the pre-rendered audio costs nothing. |
| D24 | Test calls (`/test-call`) skip quiet hours and the hourly limit, are limited to one per device per 30 s, and are recorded with `api_key_name: test-call`. | The user pressed the button on the phone; they want it to ring now. |
| D25 | All sentences agentcall itself says live in the `messages:` config section (test call, errors, ack confirmed, Bark texts). Defaults are Traditional Chinese. | Plan §20 rule 7. |
| D26 | Omitted `mode` = `text`. Omitted `device` = `default_device`, or the only paired device. | Least surprise for the common single-phone setup. |
| D27 | The media WebSocket is refused with `409 call_ended` as soon as the call has ended. The token itself is signed for the ring ladder + 30 min. | Plan says "valid until 60 s after the end" to allow reconnects; a reconnect after the end has nothing to join, so the call state is the real gate. |
| D28 | Webhooks are delivered per call in order by one goroutine, 3 retries (1 s / 5 s / 25 s). | Ordered events are easier for receivers. |
| D29 | Transcripts are never logged — only length and a short SHA-256 prefix. Query strings are never logged (the media URL carries the token). | Plan §15. |

## Added after M0/M1 on the real phone (2026-12-01)

| # | Decision | Why |
|---|---|---|
| D30 | **Callback (回撥未接來電)**, not in `plan.md`: `POST /v1/devices/{id}/callback` starts a `mode: callback` session the phone joins without a push. It plays every missed call not yet heard (last 24 h, newest 5, oldest first), each prefixed with a template intro such as 「這是今天凌晨12點41分，Hermes打來的電話：」, listens when the original call expected an answer, and delivers that answer to the original call (`callback_result`, `called_back_at`, event `call.callback`, webhook). | Sam asked for it. Delivering late answers means a callback still closes the loop for the agent that called. |
| D31 | Every callback sentence is a config template (`callback.*`) with placeholders for caller, date, weekday, period of day, 12/24-hour time and "ago"; a request can override the intro with `callback_intro`. | Sam asked for the wording, including the caller and time parts, to be customizable. |
| D32 | `escalation.alarmkit` defaults to on. | M0: scheduling from the PushKit handler works and the alarm rings on time in silent mode + Sleep. |
| D33 | After the phone reports `blocked` (Focus), the next attempt comes after 20 s instead of `retry_gap_s`. | M0: the second call within 3 minutes gets through Sleep; sooner is better for waking up. |
| D34 | The app keeps ringing when its media socket fails while ringing, and connects again when answered. | M0 calls stopped ringing after ~7 s because the socket to a dummy URL failed; a flaky network must not cut the ring short. |
| D35 | `tools/dev_speech.py`: a local OpenAI-compatible TTS (macOS `say`, Taiwanese voice Meijia) / STT (faster-whisper) for development on a Mac. | Quick zh-TW TTS for real-phone tests without Docker; production still uses speaches or a cloud provider. |
| D36 | STT default model: `Systran/faster-whisper-small`; speaches CPU image in `docker-compose.yml`. | Production runs on CPU (Sam). Measured on the M4 Pro Mac (speaches CPU in OrbStack, 11.7 s clip): small ≈ 3 s, medium 8.5–11 s with the identical transcript. A real call: 10.9 s of speech → 3.7 s STT, accurate zh-TW text. |
| D37 | Default ringtone = the phone's own ringtone (`ringtoneSound = nil`); the built-in alarm tone and an imported file are options. In-app full-screen call view (speaker, route, mute, keypad, hang up) because iOS shows no system call screen when a call is answered unlocked. Processing sound: 1.2 s pause between repeats. | Sam's feedback on the real phone. |
| D38 | **Calling an agent (「打給 Hermes」)**, not in `plan.md`: `GET /v1/devices/{id}/agents`, `POST /v1/devices/{id}/dial` start a `mode: inbound` session that the phone joins like a callback. Agents are OpenAI-compatible `/chat/completions` endpoints (the Hermes API server) streamed sentence by sentence into TTS, or webhooks. A default system prompt tells the agent it is on the phone; `[[hangup]]` in an answer ends the call; a short goodbye from the user ends it too. | Sam asked whether he can call Hermes. Hermes ships an OpenAI-compatible API server, so no Hermes-specific code is needed and any similar agent works. |
| D39 | Hermes integration ships as an agentskills.io skill (`integrations/hermes/agent-call/SKILL.md`) on top of the MCP tools. | MCP gives the tools; the skill gives the judgment: when to call, how to phrase spoken text, how to read results. |
| D40 | Deployment next to Hermes: `docs/deploy.md`, every compose port bound to 127.0.0.1 by default, only `/v1/media/*`, `/v1/devices/*` and `/healthz` behind the HTTPS proxy, `host.docker.internal` to reach Hermes' API server. | Sam runs Agent Call on the Hermes machine behind his own reverse proxy. |
| D41 | TTS default: our own `tools/edge-tts` (OpenAI-compatible wrapper around the newest `edge-tts`, voice zh-TW-HsiaoChenNeural). | Tested 2026-12-01: the `travisvn/openai-edge-tts` image fails with 403 (old edge-tts inside), speaches' Kokoro rejects Chinese (espeak "zh"), while edge-tts 7.4.2 works (~1 s per sentence). Building our image from the newest library lets a rebuild fix future breakage. |
| D42 | STT default `Systran/faster-whisper-base` (int8, model kept loaded with `STT_MODEL_TTL=-1`, warmed up at server start), end-of-speech silence 700 ms. Supersedes the model choice in D36. | Sam found STT too slow. Measured (11.7 s clip, M4 Pro CPU): small 3.1 s warm / 5.3 s after the model had been unloaded, base 1.0 s with the same transcript. The idle unload explained a 4.5 s STT on a 12-character answer. |

## iOS

| # | Decision | Why |
|---|---|---|
| D40 | Swift 5 language mode (`SWIFT_VERSION = 5.0`) on Xcode 27. | CallKit/PushKit delegate code under Swift 6 strict concurrency adds risk without benefit for v1. |
