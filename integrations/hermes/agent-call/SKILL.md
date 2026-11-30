---
name: agent-call
description: Phone the user on their iPhone (native incoming-call screen, rings even when the phone is locked) to tell them something, ask a question and get the spoken answer back as text, record a voice reply, or wake them up. Use when the user must hear something now, when you need their decision and they are away from the screen, for reminders, and for wake-up calls. Needs the `agentcall` MCP server (tools call_user, call_turn, call_hangup, call_status).
---

# Agent Call — phoning the user

Agent Call rings the user's iPhone like a real phone call. You decide what to
say; Agent Call speaks it, listens, and returns what the user said.

## When to call

- Call when the user **must hear it now** or you **need their answer** and a
  chat message would likely be missed: meeting starting soon, a decision that
  blocks your work, something going wrong, an alarm they asked for.
- Do **not** call for things a message can carry, to report routine progress,
  or more than once for the same thing unless they asked you to keep trying.
- Respect the user's quiet hours. The server refuses normal calls during quiet
  hours (HTTP 423 `quiet_hours`); only use `priority: "urgent"` to wake
  someone or for a real emergency — urgent calls retry, escalate to a loud
  alarm and break through Focus.

## What to say (it is spoken aloud)

- One or two short, conversational sentences, in the user's language
  (Traditional Chinese for this user).
- No URLs, code, file paths, markdown, lists, emoji or long digit strings.
  Write numbers and times the way you would say them.
- Put the important part first: 「十分鐘後有週會，在三樓會議室。」

## Tools

| Tool | Use |
|---|---|
| `call_user` | `message` (required); `expect`: `none` (just tell them), `ack` (wait for any answer or a press of 1 to confirm they heard it), `text` (default — returns what they said), `voice` (returns a recording URL); `keep_open: true` starts a conversation; `priority`; `caller_name` (shown on the call screen, e.g. "Hermes"). Blocks until the result is in. |
| `call_turn` | Next line of a `keep_open` conversation: `call_id`, `message`, `expect` (`text` default, `voice`, `none`). Returns what they answered. |
| `call_hangup` | End a conversation, optionally with a last `message` (e.g. 「好，晚安。」). |
| `call_status` | Full state of a call, including a late answer from a callback. |

### Conversations (`keep_open: true`)

After each answer the user hears a "processing" sound while you think. You
**must** send `call_turn` or `call_hangup` within about 90 seconds, otherwise
the call ends by itself. Keep each line short; end with `call_hangup` when
done.

## Reading the result

- `status: ended`, `end_reason`:
  - `completed` — done; `result.text` holds the answer for `expect: text`.
  - `missed` — not answered after all retries. Don't call again right away.
    The user can **call back later**: they then hear your message and their
    answer arrives later on the same call (`call_status` → `callback_result`).
  - `declined` — they rejected the call: they are busy. Send a message instead.
  - `hangup_user` — they hung up mid-call.
  - `push_failed` / `error` — the phone could not be reached; tell the user by
    message.
- `result.kind`: `speech` (with `text`), `no_speech` (they said nothing),
  `dtmf` (keys), `hangup`. Speech-to-text can contain wrong homophones;
  interpret by meaning, and confirm anything important.
- HTTP errors: `409 device_busy` (a call is running — wait), `423
  quiet_hours`, `429 rate_limited` (too many calls this hour — stop calling).

## Without MCP

The same is available from a shell:

```bash
agentcall call --say "九點有會議，要延後嗎？" --expect text --json
# exit code 0 answered, 2 missed, 3 declined, 1 error
```
