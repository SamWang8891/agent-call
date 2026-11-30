# iOS app setup and manual tests

The iOS client lives in `ios/`. It receives a PushKit VoIP push, shows a
native CallKit incoming call, and after you answer it plays the server's audio
and streams your microphone back over the media WebSocket
(`api/media-protocol.md`). The call flow follows `plan.md` section 10.3.

## Requirements

- Xcode 27.2 or newer (iOS 27 SDK). Deployment target is iOS 17.0; AlarmKit
  features need iOS 26+ and are skipped on older systems.
- [XcodeGen](https://github.com/yonaskolb/XcodeGen) (`brew install xcodegen`).
- Only to regenerate the sounds: ffmpeg (`tools/gen_earcons.sh`).
- A real iPhone for anything CallKit/PushKit/AlarmKit (the simulator cannot
  activate CallKit call audio and does not receive real VoIP pushes).

## Generate and open the project

```bash
cd ios
xcodegen generate        # writes AgentCall.xcodeproj (gitignored)
open AgentCall.xcodeproj
```

Run `xcodegen generate` again after adding or removing files or after editing
`ios/project.yml`. It also rewrites `AgentCall/Info.plist` and
`AgentCall/AgentCall.entitlements` from `project.yml`; edit `project.yml`, not those
files.

Layout:

| Path | What |
|---|---|
| `ios/project.yml` | XcodeGen spec: `AgentCall` app + `AgentCallTests` unit tests |
| `ios/Config/Base.xcconfig` | bundle ID, team, signing style |
| `ios/AgentCall/App/` | SwiftUI app, status/settings screen, pairing form, log viewer, `Strings.swift` (all zh-TW UI text) |
| `ios/AgentCall/Push/` | PushKit registration, payload parser + planner (pure), push handler |
| `ios/AgentCall/Call/` | `CallManager` (CXProvider, per-call state machine) |
| `ios/AgentCall/Media/` | WebSocket session, protocol messages, AVAudioEngine, PCM helpers, earcons |
| `ios/AgentCall/Alarm/` | AlarmKit backup alarm |
| `ios/AgentCall/Net/` | REST client, Keychain, pair links |
| `ios/AgentCall/Resources/` | `Sounds/*.caf` (generated), asset catalog (app icon, CallKit glyph) |
| `ios/tools/render_icons.swift` | renders the app icon and CallKit glyph from an SF Symbol |

## Bundle ID, team and signing

`ios/Config/Base.xcconfig` holds the defaults:

```
AGENTCALL_BUNDLE_ID = tw.smashit.agentcall
DEVELOPMENT_TEAM = 8394H9L6SY
CODE_SIGN_STYLE = Automatic
#include? "Local.xcconfig"
```

To build under another account, do not edit that file. Create
`ios/Config/Local.xcconfig` (ignored by `ios/.gitignore`) with your own values:

```
AGENTCALL_BUNDLE_ID = com.example.agentcall
DEVELOPMENT_TEAM = ABCDE12345
```

The server's APNs topic is `<AGENTCALL_BUNDLE_ID>.voip` (`apns.bundle_id` in the
server config must match `AGENTCALL_BUNDLE_ID`).

Automatic signing registers the App ID with the Push Notifications capability
on the first device build. Background modes `voip` and `audio` are in
Info.plist; there is nothing to tick in Xcode.

## APNs environment (sandbox vs production)

The VoIP token a build gets only works with one APNs host. The app tells the
server which one when pairing and on every token update (`apns_env`).

| Build | How it is installed | `AGENTCALL_APNS_ENV` | APNs host the server must use |
|---|---|---|---|
| Debug | Run from Xcode | `sandbox` | `api.sandbox.push.apple.com` |
| Release | TestFlight / Ad Hoc | `production` | `api.push.apple.com` |

`AGENTCALL_APNS_ENV` is a per-configuration build setting in `project.yml`. It is
copied into Info.plist as `AgentCallAPNsEnv`, read at runtime, and shown on the
status screen (「APNs 環境」). The entitlement in the repo is
`aps-environment = development`; Xcode switches it to `production` when it
exports for TestFlight / Ad Hoc. A token sent to the wrong host fails with
`BadDeviceToken`. Switching between a Debug and a Release install gives a new
token; the app PUTs it to the server automatically if it is paired.

## Build and test from the command line

```bash
cd ios
xcodegen generate
# simulator build (no signing)
xcodebuild -project AgentCall.xcodeproj -scheme AgentCall \
  -destination 'generic/platform=iOS Simulator' build CODE_SIGNING_ALLOWED=NO
# device build without signing (catches device-only API problems, e.g. AlarmKit)
xcodebuild -project AgentCall.xcodeproj -scheme AgentCall \
  -destination 'generic/platform=iOS' build CODE_SIGNING_ALLOWED=NO
# unit + integration tests on a simulator (pick one from `xcrun simctl list devices available`).
# Ad-hoc sign them: CODE_SIGNING_ALLOWED=NO breaks the Keychain tests.
xcodebuild test -project AgentCall.xcodeproj -scheme AgentCall \
  -destination 'platform=iOS Simulator,name=iPhone 17e,OS=27.2' CODE_SIGN_IDENTITY=-
```

The tests cover push payload parsing and the report-then-end decision for
broken payloads, PCM conversion and 20 ms framing, media message
encode/decode, the WebSocket session against a local server (hello, ping/pong,
reconnect, give-up), CallKit reporting in the simulator, the audio engine
(playback done, flush, earcons, uplink gate), Keychain, pair links, the
bundled sounds, call-screen state labels, ringtone import (a generated 40 s
tone becomes a 30 s 16-bit CAF in `Library/Sounds`), the callback HTTP
request/response, and a real CallKit outgoing callback against the local
WebSocket server (`hello{state:"active"}` first).

Test runs are silent: in the unit-test host the call audio engine's mixer
volume is 0 and CallKit rings with the bundled `silence.caf`; the audio
tests mute their engine too, and every test ends its calls and loops in
`tearDown`.

## Sounds and icons

```bash
tools/gen_earcons.sh                 # rewrites ios/AgentCall/Resources/Sounds/*.caf
                                     # (PROCESSING_GAP_S at the top = pause between 登登登登 repeats, 1.2 s)
swift ios/tools/render_icons.swift   # rewrites the app icon and CallKit glyph
```

Both are deterministic; commit the outputs.

## Using the app

Status screen (「狀態」): server URL, device name and ID, APNs environment,
the first 8 characters of the VoIP token with 「複製完整 token」 (M0 needs the
whole hex token), time of the last push, microphone permission, current call.

Pairing:

1. On the server: `agentcall device pair --name sam-iphone`. It prints a QR code
   with `agentcall://pair?code=…&name=…&server=…`.
2. Scan it with the Camera app, or tap 「配對伺服器」 and type the server URL
   and code.
3. The device name field is prefilled from the link's `name` parameter (a
   QR scan fills everything); when typing by hand it starts with the
   iPhone's name. **It must be the name the code was created for**
   (`sam-iphone` above).
4. 「配對」. If PushKit has no token yet, the app waits up to 30 s for it.
   `device_id` and `device_secret` go to the Keychain.

Actions: 「5 秒後打給我」 asks the server for a test call
(`POST /v1/devices/{id}/test-call`); lock the phone right after.
「向伺服器查詢這台裝置」 shows what the server has stored (token prefix,
APNs environment, last seen).

Home screen: 「回撥未接來電」 starts a callback session (below). Its result
(「回撥 2 通未接來電」, 「目前有通話進行中」, errors) shows under the button, and
a red 「N 通未接來電」 tag on it counts the missed-call notifications.

Calling an agent: the 「打給 agent」 section lists the agents from
`GET /v1/devices/{id}/agents` (refreshed at launch, when the app comes to the
front, and by pulling the list down; the last list is cached). Each agent has
a button 「打給 Hermes」. It starts an outgoing CallKit call whose handle and
name are the agent's, so Phone › Recents shows "Hermes"; the app then calls
`POST /v1/devices/{id}/dial {agent}` and the session runs like a callback
(`hello{state:"active"}`, …). The server holds a conversation: greeting →
listen → the agent's reply → listen … While the agent thinks the call screen
shows 「Hermes 思考中…」. Tapping a Hermes entry in Recents dials Hermes again;
an Agent Call (「agentcall」) entry or anything unknown calls back the missed
calls. Siri: 「嘿 Siri，用 Agent Call 打給 Hermes」 is handled in the app
(SiriKit `INStartCallIntent`, no extension); the app asks for Siri permission
once agents exist and registers their names as Siri vocabulary. The Siri
capability is in the entitlements; automatic signing adds it to the App ID.

Missed-call notifications: iOS posts none for VoIP calls, so the app posts a
local one when a ringing call ends unanswered — local ring timeout, CallKit
refusing it (Focus), or the server's `ring_cancel{reason:"timeout"}`; never
for a decline. Title 「未接來電」, subtitle the caller (「（第 N 次）」 for
retries), body the push `preview` (or 「點一下回撥」), id `missed-<call_id>` so
retries replace each other, app badge = number of missed-call notifications.
Tapping it or its 「回撥」 action opens the app and starts a callback. Answering
a later attempt removes that call's notification; a callback that ends with
`hangup completed` removes them all and clears the badge. Permission is asked
on first launch; the state is 「通知」 on the status screen.

Call screen: once a call is answered (or a callback starts) the app shows a
dark full-screen call view, also when you open the app from the green call
pill or banner of an unlocked phone. It shows the caller, the state
(連線中 / 播放中 / 請說話 / 處理中 / 等待中, from the media messages), the
elapsed time, the current output (擴音 / 聽筒 / 藍牙 / 耳機 / AirPlay), and a
fixed 2×2 grid of 靜音, 鍵盤 (DTMF 0–9 * #), 擴音 (speaker on/off), 音訊 (route
picker for Bluetooth/AirPlay), plus 掛斷. A route change (speaker, Bluetooth)
makes iOS restart the audio engine; the app rebuilds it, replays the speech
that had not been played yet and resumes the processing sound, so nothing is
lost (log: `engine restarted (re-queued N buffer(s) …)`). Mute, keys and hang-up go through CallKit,
so the system call UI stays in sync. The chevron minimizes it; 「回到通話畫面」
on the home screen brings it back.

Settings:

- 「鈴聲」: 系統預設鈴聲 (default: the phone's own ringtone), 內建鬧鐘鈴聲
  (`ringtone.caf`), or an imported file. 「匯入自訂音檔…」 takes any audio file
  iOS can decode (m4a, mp3, wav, caf, aiff …), converts it to 16-bit linear
  PCM CAF, cuts it to 30 s with a short fade, and stores it as
  `Library/Sounds/custom_ringtone_<n>.caf` (a new name per import, older
  imports are deleted). 「試聽」 plays the bundled or imported tone (the system
  ringtone cannot be played by apps). Changes apply from the next call.
- 「顯示在通話紀錄」 (`includesCallsInRecents`, on by default): calls appear in
  Phone › Recents; tapping one there opens the app and starts a callback.
- 「AlarmKit 備援鬧鐘」 (honor `alarm_at`; iOS 26+).

Callback sessions (`api/media-protocol.md`, "Callback sessions"): the app
starts an outgoing CallKit call 「Agent Call 回撥」, calls
`POST /v1/devices/{id}/callback`, connects with `hello{state:"active"}`,
reports "connected" when the socket opens, and sends `answered` once the audio
engine runs. From there it is a normal answered call: the server plays the
missed calls and listens where they expected an answer.

Debug: 「M0 AlarmKit 測試」 (alarm at now + 60 s for every call push without
`alarm_at`), 「取消所有鬧鐘」, 「模擬來電（5 秒後）」 (runs a fake payload through
the real push handler and CallKit, no server; answering plays the `done`
sound), 「模擬格式錯誤的 push」 (the report-then-end path), 「記錄」.

Log viewer (「記錄」): the last 500 lines with timestamps (push arrival,
CallKit actions, WebSocket messages, audio session and route changes, alarm
steps, errors). The file survives the app being killed after a push. Use the
share button to AirDrop it or copy it. Lines also go to the unified log
(subsystem = bundle ID), visible in Console.app.

## Manual test checklist

Record every result in [`docs/spike-results.md`](spike-results.md) (M0) and
note anything surprising in `docs/decisions.md`.

### M0 — does it ring?

Setup: Debug build on the phone, app opened once (grant microphone and
alarms). Copy the full token with 「複製完整 token」, then from the repo root:

```bash
tools/send_voip.sh --token <hex>                      # generic handle
tools/send_voip.sh --token <hex> --handle-type phone --handle +886900000000
tools/send_voip.sh --token <hex> --handle-type email --handle agentcall@example.com
tools/send_voip.sh --token <hex> --alarm-in 60        # AlarmKit backup
```

The M0 payload has a dummy `ws_url`, so after ringing the log shows the
WebSocket failing and the call ends after the 3 reconnects (about 7 s). That
is expected.

- [ ] Token appears on the status screen; 「複製完整 token」 copies the full hex.
- [ ] Push while the phone is **locked**: full-screen incoming call, ringtone plays.
- [ ] Push while **unlocked** in another app: banner call UI.
- [ ] Push with the app **in the foreground**.
- [ ] **Silent switch on**: ring or vibrate only?
- [ ] Sleep focus, no exceptions: does it show/ring?
- [ ] Sleep focus with the caller allowed (save `+886900000000` / the email as a
      contact, allow it in the focus): `phone` and `email` handle types.
- [ ] Sleep focus + second push within 3 minutes ("allow repeated calls").
- [ ] Each handle type shows the expected caller name/number on the call screen.
- [ ] Not answering: the call ends after `ring_timeout_s` (log: `ring timeout`),
      and how long iOS itself rings (~60 s?).
- [ ] App log shows `VoIP push received`, `reportNewIncomingCall …`, and for a
      push while Focus blocks it, `reportNewIncomingCall … failed: filteredByDoNotDisturb`.
- [ ] Blocked by Focus with the server running (M1+): the log then shows
      `telling the server the call was blocked`, `→ {…"state":"ringing","type":"hello"}`,
      `→ {"detail":"filteredByDoNotDisturb","reason":"blocked","type":"ended"}`,
      and the server retries after `retry_gap_s` instead of waiting for its
      ack timeout. With `alarm_at` the backup alarm is still scheduled.
- [ ] Kill the app (swipe up), send a push: it still rings, and the log
      viewer afterwards contains the lines from that background launch.
- [ ] Send a cancel (`tools/send_voip.sh --token <hex> --cancel <call_id>`)
      while ringing: the call stops. Without a ringing call: a call flashes
      and ends at once (that is required by PushKit).
- [ ] 「模擬格式錯誤的 push」 and 「模擬來電（5 秒後）」 behave the same way.
- [ ] Ringtone: 系統預設鈴聲 is selected on a fresh install and after updating
      an older build; a push rings with the phone's own ringtone. Switch to
      內建鬧鐘鈴聲: the next push uses the alarm tone.
- [ ] 「匯入自訂音檔…」: pick a song longer than 30 s from Files (m4a or mp3).
      The message says it was cut to 30 s; 「試聽」 plays it and stops by
      itself; the next push rings with it (log: `provider configuration rebuilt
      (ringtone=custom_ringtone_N.caf …)`). Import a second file: it replaces
      the first. Pick a non-audio file: a short error, nothing changes.
- [ ] Custom ringtone with the phone locked and with the silent switch on
      (same behavior as the system ringtone?). If iOS falls back to the
      default ringtone, note it: CallKit may not read `Library/Sounds`.
- [ ] 「顯示在通話紀錄」 on (default): the call shows in Phone › Recents;
      off: it does not.

AlarmKit (iOS 26+):

- [ ] `--alarm-in 60`: log shows `scheduling alarm_at alarm …` then
      `scheduled alarm … state=scheduled`, or the failure.
- [ ] Do not answer: the alarm fires on time with the phone locked and the
      silent switch on; and in Sleep focus.
- [ ] Answer or decline instead: log shows `canceled alarm …`; nothing fires.
- [ ] 「M0 AlarmKit 測試」 on, push without `--alarm-in`: alarm at now + 60 s.

### M1 — announce (needs the server)

Pair the phone first (see above).

- [ ] 「5 秒後打給我」 → lock → it rings → answer → you hear the TTS → the call
      hangs up by itself. Log: `answer`, `didActivate`, `engine started`,
      `→ {"type":"answered"}`, `← play_start`, `clip seq=1 played`,
      `→ playback_done`, `← hangup`.
- [ ] `agentcall call --say "測試" --expect none` → same; CLI prints `answered`, exit 0.
- [ ] Decline on the lock screen → server reports `declined`, CLI exit 3, no retry.
- [ ] Do not answer → `ended ring_timeout` in the log → the server retries per
      its ring settings → CLI `missed`, exit 2.
- [ ] Answer, then hang up during the speech → `ended user_hangup`.
- [ ] If iOS ends the call itself between answer and audio activation, the
      log shows `ended by iOS while answering` and the server gets
      `ended {reason:"error", detail:"system"}` (not `user_hangup`).
- [ ] Bluetooth headset connected: audio goes to it; switching routes in the
      call UI works (log shows `route change`).
- [ ] Airplane mode for a few seconds during a call: log shows reconnect
      `1/3 in 1 s` and a new `hello` with `state: active`.

Call screen:

- [ ] Phone unlocked, app in the background: a push shows the banner; answer
      on the banner, then tap the green pill → the app opens straight into
      the dark call screen (caller name, 連線中 → 播放中, timer running).
- [ ] Answer from the lock screen, unlock, open the app → call screen.
- [ ] 擴音 turns the speaker on and off; the button and the caption under the
      timer (擴音 / 聽筒 / 藍牙) follow changes made in the system call UI or by
      connecting Bluetooth (log: `speaker on`, `route change`).
- [ ] Turn the speaker on **in the middle of a sentence**: the sentence keeps
      playing from the speaker (nothing is skipped or silent), the server
      still gets exactly one `playback_done`, and during 處理中 the 登登登登
      sound keeps looping after the switch. Turn it off again: same. Hang up
      right after: no `player start failed` in the log.
- [ ] The four buttons line up in a 2×2 grid in every route; no English text.
- [ ] 音訊 opens the system route list; picking AirPods moves the audio and
      the label under the button shows the new output.
- [ ] 靜音 mutes (button filled, system UI shows muted too, log
      `→ {"on":true,"type":"muted"}`).
- [ ] 鍵盤 → `#` during speech skips to listening; the typed keys show above
      the pad; 「隱藏」 returns to the controls.
- [ ] 掛斷 ends the call (server gets `ended user_hangup`), the screen closes.
- [ ] The chevron minimizes; 「回到通話畫面 · <state>」 on the home screen
      brings it back; when the call ends the screen closes by itself.

Missed-call notifications:

- [ ] First launch asks for notifications; 「通知」 on the status screen shows
      已允許.
- [ ] Do not answer a push (locked): when it stops ringing a notification
      「未接來電」 / caller / the start of the message appears at once, with
      sound; the app icon badge shows 1; the home screen shows 「1 通未接來電」.
- [ ] The server retries the same call and you miss it again: still one
      notification, now 「Hermes（第 2 次）」; badge stays 1. A different missed
      call: two notifications, badge 2.
- [ ] Decline instead: no notification.
- [ ] Sleep focus blocks the call: a missed-call notification still appears
      (it may be held by the focus; check Notification Center).
- [ ] An audio message (no `preview`): body 「點一下回撥」.
- [ ] Tap the notification (app killed / in background / in front): the app
      opens and the callback starts. Long-press → 「回撥」: same.
- [ ] While the app is in front a missed call still shows a banner.
- [ ] Answer a later attempt of a missed call: its notification disappears.
- [ ] Callback that plays everything (`hangup completed`): all missed-call
      notifications disappear, badge and the home-screen tag go to 0.
- [ ] Swipe a notification away in Notification Center, open the app: the
      count and badge follow.

Calling an agent (needs `agents:` in the server config):

- [ ] The home screen shows 「打給 agent」 with one button per agent; with no
      agents configured the section is hidden. Pull down: the list refreshes
      (log `agents: hermes, …`). Server down: the last list stays.
- [ ] 「打給 Hermes」: outgoing call 「Hermes」, the call screen title is Hermes,
      the server greets, you speak, 「Hermes 思考中…」 with 登登登登, then the
      reply; this repeats until you hang up or say goodbye. Log:
      `dial hermes …: requesting CXStartCallAction`, `POST …/dial → HTTP 201`,
      `→ {…"state":"active","type":"hello"}`.
- [ ] Phone › Recents shows 「Hermes」; tapping it opens the app and calls Hermes
      again (log `INStartCallIntent from Recents/Siri (handle Hermes)`).
- [ ] An Agent Call / 回撥 entry in Recents still starts a callback.
- [ ] 「嘿 Siri，用 Agent Call 打給 Hermes」: first time, allow Siri for the app;
      Siri hands over to the app and the call to Hermes starts. A name that is
      not an agent: Siri says the app cannot call it.
- [ ] Remove the agent on the server, then tap its old button before
      refreshing: 「找不到這個 agent」. During another call: 「目前有通話進行中」.
- [ ] A finished dial does not clear missed-call notifications (only a
      completed callback does).

Callback:

- [ ] Miss a call (do not answer), then 「回撥未接來電」 in the app: an outgoing
      call 「Agent Call 回撥」 appears, the call screen shows 連線中, then the
      server plays 「這是…打來的電話：」 + the original message; answer it if it
      asks; the call hangs up by itself. Log: `requesting CXStartCallAction`,
      `start action`, `POST …/callback → HTTP 201`,
      `→ {…"state":"active","type":"hello"}`, `connected`, `didActivate`,
      `→ {"type":"answered"}`, `← play_start`.
- [ ] No missed calls: the message says 「沒有未接來電」 and the server says so
      and hangs up.
- [ ] Tap the Agent Call entry in Phone › Recents (app killed, and app in the
      background): the app opens and the same callback starts (log:
      `INStartCallIntent from Recents`).
- [ ] While another call is running: 「目前有通話進行中」, no second call.
- [ ] Not paired: 「還沒配對伺服器」. Server down: 「回撥失敗：連不上伺服器…」 and
      the CallKit call ends at once.

### M2 — listening (needs the server)

- [ ] `agentcall call --say "九點有會議，要延後嗎？" --expect text`: after the speech
      you hear the beep, then speak one sentence; after you stop you hear the
      processing sound (登登登登) until the hang-up; the CLI prints the text in
      Traditional Chinese.
- [ ] The mic is only sent after the beep finished (log: `listen seq=… mic open`
      after the earcon) and stops at `stop_listening` (`mic closed … N frames`).
- [ ] Stay silent → reprompt → `no_speech`.
- [ ] Press `#` on the call keypad during the speech → playback stops at once
      and the beep follows (log: `→ dtmf #`, `← listen`).
- [ ] Press `1` during an `--expect ack` call → confirmed.
- [ ] Mute in the call UI while listening → log `mute on`, `→ muted on:true`,
      no frames sent while muted; unmute resumes.
- [ ] `--expect voice` → the returned `audio_url` plays back what you said.

## Troubleshooting

| Symptom | Look at |
|---|---|
| No token on the status screen | Push capability missing from the App ID or provisioning profile; no network. |
| `BadDeviceToken` from APNs | Wrong environment: Debug = sandbox, TestFlight/Ad Hoc = production. |
| Push sent, no `VoIP push received` in the log | Wrong topic (`<bundle id>.voip`), token from another build, or iOS stopped VoIP delivery after earlier unreported pushes (reinstall the app). |
| `reportNewIncomingCall … failed: filteredByDoNotDisturb` | Focus blocked it; see the M0 matrix. The app still sends `hello` + `ended{reason:"blocked"}` so the server retries. |
| `didActivate did not arrive in time` | Known CallKit issue (plan §19); the call ends with `ended error` (2 s after answering, 5 s after a callback start). Note how often it happens. |
| Custom ringtone does not play (default ringtone instead) | The file is missing from `Library/Sounds` (the app falls back to the system ringtone and logs `custom ringtone … is missing`), or iOS ignored it; re-import or pick 內建鬧鐘鈴聲. |
| Recents tap opens the app but no callback starts | Look for `INStartCallIntent from Recents` in the log; if missing, the activity type was not delivered. |
| WebSocket `rejected with HTTP 401/404/409` | Expired/invalid `call_token`, unknown call, or the call already ended on the server. |
| Pairing fails with 「配對碼錯誤…」 | Code expired (10 min) or used, or the device name differs from the one given to `agentcall device pair --name`. |

The server must be reachable over HTTPS/WSS (App Transport Security). Plain
`http://`/`ws://` works only for local-network hosts (IP addresses on the LAN,
`.local` names), which is enough for testing at home.

## Results

M0 results go in [`docs/spike-results.md`](spike-results.md).
