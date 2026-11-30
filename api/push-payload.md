# Push payload (v1)

The server wakes the phone with a push. On iOS it is an APNs **VoIP** push
(PushKit). A later Android client would get the same `agentcall` object inside a
high-priority FCM data message (`data.agentcall` = the JSON object as a string).

## Call

```json
{
  "aps": {},
  "agentcall": {
    "v": 1,
    "type": "call",
    "call_id": "c_01JD8Y2K3M4N5P6Q7R8S9T0V1W",
    "attempt": 1,
    "caller_name": "Hermes",
    "handle": "agentcall",
    "handle_type": "generic",
    "mode": "text",
    "priority": "urgent",
    "ring_timeout_s": 45,
    "alarm_at": 1764500000,
    "ws_url": "wss://agentcall.example.com/v1/media/c_01JD8Y2K3M4N5P6Q7R8S9T0V1W",
    "call_token": "…",
    "preview": "明天早上九點的會議要延後到十點嗎？"
  }
}
```

| field | type | notes |
|---|---|---|
| `v` | int | payload version, `1` |
| `type` | string | `call` or `cancel` |
| `call_id` | string | same across retries of one call |
| `attempt` | int | 1, 2, 3 … ; each attempt uses a new CallKit UUID |
| `caller_name` | string | shown on the incoming call screen |
| `handle` | string | value for `CXHandle` |
| `handle_type` | string | `generic` \| `phone` \| `email`; chosen after the M0 test |
| `mode` | string | `announce` \| `voice` \| `text` \| `converse` |
| `priority` | string | `normal` \| `urgent` |
| `ring_timeout_s` | int | the app ends the call as unanswered after this |
| `alarm_at` | int \| absent | Unix seconds. Only for `urgent` with AlarmKit escalation on: schedule a backup alarm at this time; cancel it when the call is answered or declined |
| `ws_url` | string | media WebSocket URL without the token |
| `call_token` | string | append as `?token=` |
| `preview` | string \| absent | start of the spoken message (≤ 120 characters, `…` when cut); absent for audio messages. Shown in the app's missed-call notification |

The payload must stay under 5 KB (APNs VoIP limit). The server checks this
before sending.

APNs headers the server sends: `apns-topic: <bundle_id>.voip`,
`apns-push-type: voip`, `apns-priority: 10`,
`apns-expiration: now + ack_timeout_s + 20`.

## Cancel

```json
{ "aps": {}, "agentcall": { "v": 1, "type": "cancel", "call_id": "c_…" } }
```

Sent only when the server knows the phone is still ringing but the WebSocket
is gone. Normally `ring_cancel` over the WebSocket is used instead.

## Rules for the iOS app (do not break)

1. Every VoIP push must lead to `reportNewIncomingCall` **before** the
   PushKit completion handler is called, even when the payload cannot be
   parsed or is a `cancel`. Otherwise iOS kills the app and stops delivering
   VoIP pushes. For a broken payload or a `cancel` with no matching call,
   report a call and end it right away with `.remoteEnded` / `.failed`.
2. Connect to `ws_url` right after reporting and send `hello`.
