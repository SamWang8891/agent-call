# Media WebSocket protocol (v1)

The phone and the server exchange call audio and control messages over one
WebSocket per call. The Go server (`server/internal/media`), the iOS app
(`ios/AgentCall/Media`), `agentcall fake-device` and any later Android client all
follow this file. If code and this file disagree, fix the code or update this
file in the same change.

```
wss://<host>/v1/media/{call_id}?token=<call_token>
```

`call_token` comes from the push payload (`push-payload.md`). It is valid until
60 s after the call ends, so the app can reconnect with the same URL.

Rejections happen before the upgrade: `401` bad or expired token, `404` unknown
call, `409 call_ended` the call is already over.

## Frames

- **Text frame** = one JSON control message: `{"type": "<name>", ...fields}`.
  Unknown `type` values and unknown fields must be ignored (forward compatible).
- **Binary frame** = raw audio, no header.

| Direction | Format | Frame size | When |
|---|---|---|---|
| app → server | PCM s16le, 16 000 Hz, mono | exactly 20 ms = 640 bytes | only between `listen` and `stop_listening`, and only while not muted |
| server → app | PCM s16le, 24 000 Hz, mono | ≤ 100 ms = ≤ 4 800 bytes (even byte count) | only between `play_start` and `play_end` |

The server sends audio about as fast as real time plus a small lead (≈ 300 ms),
so the app keeps a short buffer and never needs to hold a whole sentence.

## Sequence numbers

`seq` is a positive integer the server assigns. It grows across the whole call
(it does not restart after a reconnect). `play_start`/`play_end`/
`playback_done` for one clip share a `seq`; `listen`/`stop_listening` for one
listening window share a `seq`.

## Heartbeat and reconnect

- Either side may send `{"type":"ping"}`; the other answers `{"type":"pong"}`.
  The server pings every 10 s; the app pings every 10 s too.
- Any frame received counts as proof of life. 30 s without any frame = the
  connection is dead; close it.
- The app reconnects with the same URL up to 3 times (1 s, 2 s, 4 s back-off)
  and sends `hello` again with its current `state`.
- The server keeps the call for 15 s while the socket is gone. If the app comes
  back during a turn, the server restarts that turn from its `say`. If the
  socket stays gone, the call ends with `end_reason: error`.

## App → server

| type | fields | when |
|---|---|---|
| `hello` | `call_id`, `attempt`, `app_version`, `state`: `"ringing"` \| `"active"` | first message after every (re)connect. On first connect it is the delivery receipt: the phone is ringing |
| `answered` | — | after CallKit `didActivate audioSession` and the audio engine is running |
| `declined` | — | the user declined while ringing |
| `ended` | `reason`: `user_hangup` \| `ring_timeout` \| `blocked` \| `error`, optional `detail` | any local end of the call. `blocked` = CallKit refused to show the call (Do Not Disturb / Focus / blocked caller); the app still connects, sends `hello` and then `ended{reason:"blocked", detail}` so the server can retry at once instead of waiting for the ack timeout. A call iOS ends by itself (not the user) is `error` with `detail:"system"` |
| `playback_done` | `seq` | the last sample of clip `seq` has actually been played |
| `dtmf` | `digits` (string, `0-9*#`) | the user pressed keys |
| `muted` | `on` (bool) | mute switched; while muted the app sends no audio |
| `ping` / `pong` | — | heartbeat |
| `log` | `level`: `debug`\|`info`\|`warn`\|`error`, `msg` | optional remote debug line |

## Server → app

| type | fields | app action |
|---|---|---|
| `ring_cancel` | `reason` | end the CallKit call with `.remoteEnded` (still ringing: caller gave up, call superseded, stale attempt) |
| `play_start` | `seq`, `sample_rate` (= 24000) | stop any looping earcon; get ready for audio |
| `play_end` | `seq` | no more audio for this clip; once everything queued has played, send `playback_done{seq}` |
| `listen` | `seq`, `cue`: `"beep"` \| `"none"`, `max_seconds` | stop and flush any playback still queued; stop looping earcons; if `cue` is `beep` play `listen_beep` and start sending mic audio when the beep finishes, else start right away |
| `stop_listening` | `seq` | stop sending mic audio |
| `earcon` | `name`: `listen_beep` \| `processing_loop` \| `done` \| `error`, `loop` (bool) | play the bundled sound; `loop: true` repeats until `earcon_stop`, `play_start`, `listen` or `hangup` |
| `earcon_stop` | — | stop the looping earcon |
| `hangup` | `reason` (an `end_reason`) | stop and flush audio, end the CallKit call (`.remoteEnded`), close the socket |
| `ping` / `pong` | — | heartbeat |

## Typical flows

`text` mode, answered, one sentence back:

```
app → hello {call_id, attempt:1, app_version:"1.0", state:"ringing"}
      … phone rings, user answers …
app → answered
srv → play_start {seq:1, sample_rate:24000}
srv → <binary 24 kHz> × n
srv → play_end {seq:1}
app → playback_done {seq:1}
srv → listen {seq:2, cue:"beep", max_seconds:30}
app → <binary 16 kHz, 640 B> × n        (after the beep)
srv → stop_listening {seq:2}            (VAD: speech ended)
srv → earcon {name:"processing_loop", loop:true}
      … server runs STT …
srv → hangup {reason:"completed"}
```

`#` during playback: the app sends `dtmf {digits:"#"}`; the server stops
streaming the clip and sends `listen` (which flushes what the app still has
queued). No `playback_done` is expected for a clip cut short this way.

Declined: `app → hello`, `app → declined`, socket closes.
Missed (app side): local ring timer fires → `app → ended {reason:"ring_timeout"}`.
Blocked by Focus: `app → hello`, `app → ended {reason:"blocked", detail:"filteredByDoNotDisturb"}` — the server counts the attempt as unanswered and retries after `retry_gap_s` (the iOS repeated-calls exception may let the next one through).

## Phone-started sessions (callback, dial)

Two kinds of session start on the phone, with no push and no ringing:

- **callback**: the user calls back missed calls (button in the app, the
  missed-call notification, or an Agent Call entry in iPhone Recents).
- **dial**: the user calls an agent such as Hermes (agent list in the app,
  Recents, or Siri 「用 Agent Call 打給 Hermes」 → `INStartCallIntent` whose
  contact name matches an agent name). The HTTP call is
  `POST /v1/devices/{id}/dial {agent}` instead of `/callback`.

Both follow the same steps:

1. The app starts an outgoing CallKit call (`CXStartCallAction`), configures
   the audio session (same rules as answering), and reports
   `startedConnectingAt`.
2. It calls `POST /v1/devices/{id}/callback` or `/dial` (device secret) and
   gets `ws_url` + `call_token`.
3. It connects and sends `hello{call_id, attempt:1, app_version, state:"active"}`.
   When the socket is open it reports `connectedAt` to CallKit.
4. From here it is a normal answered call: the server sends `play_start`…,
   `listen`…, and finally `hangup{reason:"completed"}`. The app still sends
   `answered` once `didActivate` has started the audio engine; the server
   waits for it (max 5 s) before playing so the first words are not lost.

If the HTTP call or the socket fails, the app ends the CallKit call with
`.failed` and shows the error.

## Half duplex

v1 never plays and listens at the same time. The server does not send audio
between `listen` and `stop_listening`, and the app does not send mic audio
outside that window. The media layer in the server sits behind a `Transport`
interface so a v2 WebRTC transport can be added without touching the call
engine.
