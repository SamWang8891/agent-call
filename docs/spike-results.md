# M0 results — does it ring, and can it wake someone?

Fill this in from real-device tests (plan §18 M0). The defaults in
`config.yaml` (`call.handle_type`, `escalation.alarmkit`) are set from here.

Device / iOS version: iPhone 17 Pro (iPhone18,1), iOS 27.2 (24B119)  App build: Debug (sandbox)  Date: 2026-12-01

How to send a push: copy the full VoIP token in the app (「複製完整 token」), then

```bash
tools/send_voip.sh --token <hex> [--handle-type generic|phone|email] [--handle <value>] [--alarm-in 60]
# or: cd server && go run ./cmd/agentcall test-push --token <hex> …
```

## Log

- 2026-12-01 00:15 — first push (`send_voip.sh`, sandbox, generic handle) accepted by APNs (HTTP 200); the second push rang the phone with the native call screen ("Agent Call 測試"). PushKit → CallKit path confirmed on a real device. Screen/ringer state not recorded for this one.

## Ringing matrix

Legend: ✅ rings with sound · 📳 vibrates only · 🔕 silent / no call UI · ⏱ seconds until the call UI showed

| # | Screen | Ring/silent switch | Focus | Handle type | Result | Notes |
|---|---|---|---|---|---|---|
| 1 | locked | ring | off | generic | ✅ very loud | call UI immediately (~1 s); rang ~10 s — M0 pushes carry a dummy ws_url, so the app gave up on the media socket and ended the call (not an iOS limit; measure ring length with the real server) |
| 2 | unlocked (other app) | ring | off | generic | | |
| 3 | app in foreground | ring | off | generic | | |
| 4 | locked | silent | off | generic | 📳 vibrate only | same as a normal phone call: the call UI shows, no ringtone. Waking someone in silent mode needs the escalation ladder (AlarmKit / Bark) |
| 5 | locked | ring | Sleep ("Allow Calls From" = a few named people, app not listed; "Allow Repeated Calls" on) | generic | 🔕 nothing | 00:32:21, 3 min 23 s after the previous push: blocked completely (no sound, no vibration). An earlier try only 38 s after another push did ring — that was the repeated-calls exception |
| 6 | locked | ring | Sleep, contact allowed | phone (saved as contact) | (skipped) | not needed: repeated calls already get through Sleep; revisit only if a first-ring bypass is wanted |
| 7 | locked | ring | Sleep, contact allowed | email (saved as contact) | (skipped) | same as #6 |
| 8 | locked | ring | Sleep + second call within 3 min | generic | ✅ sound + vibration | 00:32:46, 25 s after #5 was blocked: the repeated-calls exception lets the VoIP call through. (An earlier try at 00:28:58 also rang.) |
| 9 | locked | silent | Sleep + second call within 3 min | phone (contact) | | |

How long does it ring before iOS stops it (expect ~60 s)? ____

## AlarmKit (iOS 26+)

| # | Test | Result | Notes |
|---|---|---|---|
| A1 | Scheduling from the PushKit handler (`--alarm-in 60`) succeeds (see app log) | ✅ | push 00:33:51 (urgent, alarm_at +60 s); the alarm fired, so scheduling from the push handler works |
| A2 | Alarm fires on time, locked + silent switch | ✅ (covered by A3) | A3 had silent mode on as well |
| A3 | Alarm fires on time in Sleep focus | ✅ loud, on time | locked + silent + Sleep focus: the call itself only vibrated (let through as a repeated call), then the alarm rang aloud on time (~00:34:51). Dismissing it left nothing odd behind |
| A4 | Answering the call cancels the alarm | (todo with the real server) | M0 pushes have no media server, so answering can't complete |

## Conclusions (2026-12-01)

| Phone state | First call | What wakes the user |
|---|---|---|
| Ringer on, no Focus | rings loudly at once | the call |
| Silent mode | vibrates only (like a normal call) | the AlarmKit backup alarm (rings aloud in silent mode, on time) |
| Sleep Focus, app not allowed | blocked completely | a second call within 3 minutes ("Allow Repeated Calls", on by default) |
| Silent + Sleep | blocked, or vibrates when repeated | the AlarmKit alarm |

- `call.handle_type` default: **generic**. Contact-based handles (#6/#7) were skipped: the repeated-calls exception already gets through Sleep.
- `escalation.alarmkit`: **on**. Scheduling from the PushKit handler works, and the alarm rings aloud on time even in silent mode + Sleep.
- Ring ladder: keep `ring.retry_gap_s` < 180 (90 is fine). When the app reports `blocked`, retrying sooner (e.g. 20 s) gets the repeated-calls exception faster.
- Follow-ups found: (1) the app ends a *ringing* call ~7 s after its media socket fails — it should keep ringing until `ring_timeout_s`; (2) measure the real ring length (iOS ~60 s cap) once the server runs; (3) A4 with the real server.
