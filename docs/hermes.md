# Using Agent Call with Hermes

Two directions:

1. **Hermes calls you** — Hermes uses the Agent Call MCP tools (plus the
   skill that tells it when and how to call).
2. **You call Hermes** — tap 「打給 Hermes」 in the app (or the Hermes entry in
   iPhone Recents). Agent Call turns your speech into text, sends it to the
   Hermes API server and speaks Hermes' answer back.

# 1. Hermes calls you

Install the skill:

```bash
cp -r integrations/hermes/agent-call ~/.hermes/skills/
```

Then connect the MCP server. Two ways:

## stdio (recommended)

Install the `agentcall` binary on the machine that runs Hermes, then:

```yaml
# ~/.hermes/config.yaml
mcp_servers:
  agentcall:
    command: "agentcall"
    args: ["mcp"]
    env:
      AGENTCALL_URL: "https://agentcall.example.com"
      AGENTCALL_API_KEY: "rk_…"          # agentcall apikey new --name hermes
```

Hermes passes only a few safe environment variables to stdio MCP servers, so
the URL and key **must** be in `env:` above — exporting them in your shell is
not enough.

## Streamable HTTP

The server serves the same tools at `https://agentcall.example.com/mcp`. Send the
API key as `Authorization: Bearer rk_…` (see the Hermes MCP config reference
for how to set headers on an HTTP MCP server).

## Tools

| Tool | Use |
|---|---|
| `call_user` | Call and say `message`. `expect`: `none` (just say it), `ack` (wait for "OK" / press 1), `text` (default: return what the user said), `voice` (return a recording URL). `keep_open: true` starts a conversation. |
| `call_turn` | Next line of a `keep_open` conversation; returns what the user answered. |
| `call_hangup` | End the call, optionally saying a last `message`. |
| `call_status` | Full state of a call. |

Rules the tool descriptions give the agent:

- `message` is spoken aloud: one or two short, conversational sentences. No
  URLs, code, long numbers or markdown.
- With `keep_open: true` the user hears a "processing" sound after each answer.
  Call `call_turn` or `call_hangup` within `caller_timeout_s` (default 90 s) or
  the call ends by itself.
- Use `priority: urgent` only to wake someone up or for real emergencies.

## Example: meeting reminders with Hermes cron

Ask Hermes once:

> Every 5 minutes, check my calendar. If an event starts in the next 10
> minutes and you have not called me about it yet, call me with `call_user`,
> `expect: ack`, and a one-sentence reminder like「十分鐘後有『週會』，在三樓會議室。」.
> Remember which events you already called about.

Hermes' built-in cron runs the check; Agent Call only makes the call.

## Example: a short conversation

> Call me and ask what time I want to get up tomorrow, then set a reminder for that time.

Hermes will typically do:

1. `call_user { message: "明天想幾點起床？", keep_open: true }` → `result.text: "七點半"`
2. `call_turn { call_id, message: "好，七點半叫你。還有別的事嗎？", expect: "text" }` → `"沒有了"`
3. `call_hangup { call_id, message: "晚安！" }`

# 2. You call Hermes

Hermes has an OpenAI-compatible API server; Agent Call talks to it like any
chat client.

1. Enable it in `~/.hermes/.env` and restart `hermes gateway`:

   ```bash
   API_SERVER_ENABLED=true
   API_SERVER_KEY=<a long random string>
   # Only when Agent Call runs on another machine (default is 127.0.0.1):
   API_SERVER_HOST=0.0.0.0
   # API_SERVER_PORT=8642
   ```

2. Add Hermes to the Agent Call config and put the key in `.env`
   (`HERMES_API_KEY=…`):

   ```yaml
   agents:
     - id: hermes
       name: Hermes            # what the app, Recents and Siri show
       kind: openai_chat
       base_url: "http://<hermes host>:8642/v1"
       api_key_env: HERMES_API_KEY
   ```

   Optional per agent: `system_prompt`, `greeting`, `thinking`,
   `thinking_after_s`, `timeout_s`, `goodbye_phrases`, `farewell`, `tts`,
   `voice`, `silence_ms`, `max_call_minutes` (defaults in `agent_defaults:`).

3. Restart `agentcall serve`. The app shows 「打給 Hermes」.

How a call goes: greeting → you talk → (processing sound while Hermes thinks
and uses its tools; after `thinking_after_s` you hear 「我還在處理」) → Hermes'
answer is spoken sentence by sentence as it streams in → you talk again …
Saying a short goodbye (「好，再見」) or Hermes ending the conversation (it adds
`[[hangup]]`, which the default system prompt explains) ends the call. Each
exchange is stored as a turn of the call (`GET /v1/calls/{id}`).

The phone conversation is its own API session: it does not continue a
Telegram or CLI conversation, but Hermes' long-term memory and tools apply.

Any other agent works the same way if it offers an OpenAI-compatible
`/chat/completions` endpoint, or use `kind: webhook` (`url:`): Agent Call
POSTs `{call_id, turn, text, history}` and expects `{"say": "...", "hangup": false}`.
