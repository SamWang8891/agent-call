# Using Agent Call from Hermes

Hermes talks to Agent Call over MCP. Two ways:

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
