# Deploying Agent Call

This sets up the server on a Linux (or macOS) machine with Docker, next to
Hermes. Plan for about 30 minutes.

```
iPhone ──HTTPS/WSS──▶ reverse proxy / tunnel ──▶ agentcall :8080 (Docker)
                                                   ├─ speaches :8000   (STT, local)
                                                   ├─ edge-tts :5050   (TTS, Taiwanese voice, tools/edge-tts)
                                                   └─ Hermes API :8642 (on the host, for 「打給 Hermes」)
Hermes ──MCP (agentcall mcp)──▶ agentcall :8080 (127.0.0.1)
```

## 1. What you need

- Docker with the compose plugin, `git`, `curl`, `openssl`.
- The APNs key `AuthKey_<KEYID>.p8`, its Key ID and the Apple Team ID. The
  key never goes into git: copy it to the server yourself
  (`scp AuthKey_XXXX.p8 server:agent-call/secrets/`).
- The app's bundle id (`tw.smashit.agentcall`) — the APNs topic.
- For use away from home: a public HTTPS hostname that reaches this machine
  (Cloudflare Tunnel or Caddy, §5). On home Wi-Fi only, the LAN IP works too.
- Optional, to call Hermes from the phone: Hermes on the same machine.

## 2. Get the code and secrets in place

```bash
git clone https://github.com/SamWang8891/agent-call ~/agent-call
cd ~/agent-call
mkdir -p secrets && chmod 700 secrets      # put AuthKey_XXXX.p8 here (chmod 600)
cp .env.example .env && chmod 600 .env
cp config.example.yaml config.yaml
```

Fill `.env`:

```bash
AGENTCALL_SERVER_SECRET=$(openssl rand -hex 32)   # paste the value
EDGE_TTS_API_KEY=$(openssl rand -hex 16)          # any string
HERMES_API_KEY=<API_SERVER_KEY from ~/.hermes/.env>   # only for calling Hermes
```

## 3. Edit `config.yaml`

| Key | Value |
|---|---|
| `public_base_url` | the HTTPS URL of §5, e.g. `https://agentcall.example.com` (LAN only: `http://<LAN IP>:8080`) |
| `default_device` | the name you will pair the phone with, e.g. `sam-iphone` |
| `apns.driver` | `real` |
| `apns.team_id` / `key_id` / `key_path` / `bundle_id` | e.g. `8394H9L6SY` / `2GV63S5TJR` / `/secrets/AuthKey_2GV63S5TJR.p8` / `tw.smashit.agentcall` |
| `api_keys` | one line per caller, created below |
| `stt.providers.local.model` | `Systran/faster-whisper-base` (~1 s per sentence on CPU; `small` is ~3× slower, a bit more accurate) |
| `tts.default` | `edge` (Taiwanese voice through `tools/edge-tts`, needs internet). speaches' Kokoro cannot speak Chinese at the moment |
| `agents` | Hermes at `http://host.docker.internal:8642/v1` (already in the example) |
| `policy.quiet_hours` | optional, e.g. `{ start: "01:00", end: "07:30", tz: "Asia/Taipei" }` |

Create API keys (each prints the key once plus the line for `api_keys:`):

```bash
docker compose build agentcall
docker compose run --rm --no-deps agentcall apikey new --name hermes
docker compose run --rm --no-deps agentcall apikey new --name cli
```

Keep the keys: Hermes gets the `hermes` one, your shell the `cli` one.

## 4. Start

```bash
docker compose up -d
curl -X POST http://127.0.0.1:8000/v1/models/Systran/faster-whisper-base    # STT model, once
curl -s http://127.0.0.1:8080/healthz                                         # {"ok":true,...}
docker compose logs -f agentcall
```

Updating later: `git pull && docker compose up -d --build`.

## 5. Make it reachable from the phone

Only port 8080 of agentcall is published (on 127.0.0.1; set
`AGENTCALL_BIND=0.0.0.0` in `.env` when the proxy runs on another machine and
limit 8080 to the proxy with your firewall), and only these paths need to be
public:

- `/v1/media/*` — the call audio WebSocket (the proxy must pass WebSocket upgrades)
- `/v1/devices/*` — pairing, token updates, callback, 「打給 Hermes」, test call
- `/healthz` — optional

Keep everything else private: `/metrics` has no authentication, `/v1/calls`
and `/mcp` are for Hermes on the same machine, and ports 8000, 5050 and 8642
stay on localhost.

Cloudflare Tunnel (`~/.cloudflared/config.yml`):

```yaml
ingress:
  - hostname: agentcall.example.com
    path: ^/(v1/media|v1/devices|healthz)
    service: http://localhost:8080
  - service: http_status:404
```

Caddy (automatic HTTPS):

```
agentcall.example.com {
    @public path /v1/media/* /v1/devices/* /healthz
    reverse_proxy @public 127.0.0.1:8080
    respond 404
}
```

iOS requires TLS for host names; plain `http://` only works with an IP
address on the local network.

## 6. Pair the phone

The CLI can run inside the container (or install it natively with
`go install github.com/SamWang8891/agent-call/server/cmd/agentcall@latest`):

```bash
docker compose exec -e AGENTCALL_URL=http://127.0.0.1:8080 -e AGENTCALL_API_KEY=<cli key> \
  agentcall agentcall device pair --name sam-iphone --qr-png /data/pair.png
docker compose cp agentcall:/data/pair.png ./pair.png
```

Scan the QR code with the iPhone camera (or type the server URL, code and
name in the app), allow notifications and the microphone. Re-pairing a name
replaces the old device. Then:

```bash
docker compose exec -e AGENTCALL_URL=http://127.0.0.1:8080 -e AGENTCALL_API_KEY=<cli key> \
  agentcall agentcall call --say "這是 Agent Call 的測試電話。" --expect none
```

## 7. Hermes on the same machine

See [hermes.md](hermes.md). In short:

- **Hermes calls you**: install the CLI natively (`go install …` above),
  copy `integrations/hermes/agent-call` to `~/.hermes/skills/`, and add the
  MCP server with `AGENTCALL_URL: http://127.0.0.1:8080` and the `hermes` key.
- **You call Hermes**: in `~/.hermes/.env` set `API_SERVER_ENABLED=true`,
  `API_SERVER_KEY=<HERMES_API_KEY>` and `API_SERVER_HOST=0.0.0.0` (the
  agentcall container reaches the host through `host.docker.internal`; keep
  8642 closed in the firewall), restart `hermes gateway`, then
  `docker compose restart agentcall`. The app shows 「打給 Hermes」.

## Troubleshooting

| Symptom | Check |
|---|---|
| Push fails with `BadDeviceToken` | Xcode debug builds use the APNs sandbox, TestFlight/Ad Hoc production; the app reports its environment when pairing — re-pair after switching builds |
| Phone rings but the call has no sound / ends at once | `public_base_url` must be the URL the phone reaches; the proxy must pass WebSockets on `/v1/media/*` |
| `502 tts_failed` | `docker compose logs edge-tts`: a 403 from Microsoft means `docker compose build --pull edge-tts && docker compose up -d edge-tts`; it also needs internet |
| Answers come back as `no_speech` | the STT model was not downloaded (§4) |
| 「打給 Hermes」 says Hermes does not answer | `HERMES_API_KEY` matches `API_SERVER_KEY`; `curl http://127.0.0.1:8642/v1/models -H "Authorization: Bearer …"` on the host; Hermes listens on 0.0.0.0 |
