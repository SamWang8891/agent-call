#!/usr/bin/env bash
# Send one APNs VoIP push with nothing but curl and openssl (milestone M0).
#
#   tools/send_voip.sh --token <hex> [--env sandbox|production] \
#       [--key secrets/AuthKey_XXXX.p8] [--key-id XXXX] [--team-id YYYY] \
#       [--bundle-id tw.smashit.agentcall] [--caller "Agent Call 測試"] \
#       [--handle agentcall] [--handle-type generic|phone|email] \
#       [--priority normal|urgent] [--ring-timeout 45] [--alarm-in 60] [--cancel CALL_ID] [--dry-run]
#
# Defaults come from env vars AGENTCALL_APNS_KEY, AGENTCALL_APNS_KEY_ID, AGENTCALL_APNS_TEAM_ID,
# AGENTCALL_BUNDLE_ID. With exactly one secrets/AuthKey_*.p8 the key and key id are found
# automatically. The pushed call has a dummy ws_url, so the phone rings but the app's
# WebSocket connect fails — that is expected in M0.
set -euo pipefail

cd "$(dirname "$0")/.."

TOKEN=""
ENVIRONMENT="sandbox"
KEY="${AGENTCALL_APNS_KEY:-}"
KEY_ID="${AGENTCALL_APNS_KEY_ID:-}"
TEAM_ID="${AGENTCALL_APNS_TEAM_ID:-8394H9L6SY}"
BUNDLE_ID="${AGENTCALL_BUNDLE_ID:-tw.smashit.agentcall}"
CALLER="Agent Call 測試"
HANDLE="agentcall"
HANDLE_TYPE="generic"
PRIORITY="normal"
RING_TIMEOUT=45
ALARM_IN=""
CANCEL=""
DRY_RUN=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --token) TOKEN="$2"; shift 2 ;;
    --env) ENVIRONMENT="$2"; shift 2 ;;
    --key) KEY="$2"; shift 2 ;;
    --key-id) KEY_ID="$2"; shift 2 ;;
    --team-id) TEAM_ID="$2"; shift 2 ;;
    --bundle-id) BUNDLE_ID="$2"; shift 2 ;;
    --caller) CALLER="$2"; shift 2 ;;
    --handle) HANDLE="$2"; shift 2 ;;
    --handle-type) HANDLE_TYPE="$2"; shift 2 ;;
    --priority) PRIORITY="$2"; shift 2 ;;
    --ring-timeout) RING_TIMEOUT="$2"; shift 2 ;;
    --alarm-in) ALARM_IN="$2"; shift 2 ;;
    --cancel) CANCEL="$2"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,17p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 64 ;;
  esac
done

[[ -n "$TOKEN" ]] || { echo "--token is required (copy it from the app)" >&2; exit 64; }

if [[ -z "$KEY" ]]; then
  shopt -s nullglob
  keys=(secrets/AuthKey_*.p8)
  shopt -u nullglob
  [[ ${#keys[@]} -eq 1 ]] || { echo "pass --key (found ${#keys[@]} keys in secrets/)" >&2; exit 64; }
  KEY="${keys[0]}"
fi
if [[ -z "$KEY_ID" ]]; then
  KEY_ID="$(basename "$KEY" .p8)"; KEY_ID="${KEY_ID#AuthKey_}"
fi

case "$ENVIRONMENT" in
  sandbox) HOST="https://api.sandbox.push.apple.com" ;;
  production) HOST="https://api.push.apple.com" ;;
  *) echo "--env must be sandbox or production" >&2; exit 64 ;;
esac

b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }

# ES256 JWT. openssl emits a DER signature; JWS wants raw r||s (32 bytes each).
NOW="$(date +%s)"
HEADER="$(printf '{"alg":"ES256","kid":"%s"}' "$KEY_ID" | b64url)"
CLAIMS="$(printf '{"iss":"%s","iat":%s}' "$TEAM_ID" "$NOW" | b64url)"
SIGNING_INPUT="$HEADER.$CLAIMS"
DER_HEX="$(printf '%s' "$SIGNING_INPUT" | openssl dgst -sha256 -sign "$KEY" | xxd -p | tr -d '\n')"
# Parse SEQUENCE { INTEGER r, INTEGER s } by hand (short-form lengths; always true for P-256).
# No command substitution here: the parser has to update $pos in this shell.
pos=4 # skip 30 LL
INTS=()
for _ in 1 2; do
  len=$((16#${DER_HEX:$((pos + 2)):2}))
  val="${DER_HEX:$((pos + 4)):$((len * 2))}"
  pos=$((pos + 4 + len * 2))
  while [[ ${#val} -gt 64 && "${val:0:2}" == "00" ]]; do val="${val:2}"; done  # drop sign padding
  while [[ ${#val} -lt 64 ]]; do val="0$val"; done                              # left-pad to 32 bytes
  INTS+=("$val")
done
R="${INTS[0]}"; S="${INTS[1]}"
SIG="$(printf '%s%s' "$R" "$S" | xxd -r -p | b64url)"
JWT="$SIGNING_INPUT.$SIG"

if [[ -n "$CANCEL" ]]; then
  BODY="$(printf '{"aps":{},"agentcall":{"v":1,"type":"cancel","call_id":"%s"}}' "$CANCEL")"
else
  CALL_ID="c_M0$(date +%s)$(openssl rand -hex 4 | tr 'a-f' 'A-F')"
  ALARM_FIELD=""
  if [[ -n "$ALARM_IN" ]]; then ALARM_FIELD="$(printf ',"alarm_at":%s' "$((NOW + ALARM_IN))")"; fi
  BODY="$(printf '{"aps":{},"agentcall":{"v":1,"type":"call","call_id":"%s","attempt":1,"caller_name":"%s","handle":"%s","handle_type":"%s","mode":"announce","priority":"%s","ring_timeout_s":%s%s,"ws_url":"wss://invalid.example/v1/media/%s","call_token":"m0"}}' \
    "$CALL_ID" "$CALLER" "$HANDLE" "$HANDLE_TYPE" "$PRIORITY" "$RING_TIMEOUT" "$ALARM_FIELD" "$CALL_ID")"
  echo "call_id: $CALL_ID"
fi

if [[ $DRY_RUN -eq 1 ]]; then printf 'jwt: %s\nbody: %s\n' "$JWT" "$BODY"; exit 0; fi

echo "POST $HOST/3/device/${TOKEN:0:8}… ($ENVIRONMENT, topic $BUNDLE_ID.voip)"
curl --silent --show-error --http2 \
  --header "authorization: bearer $JWT" \
  --header "apns-topic: $BUNDLE_ID.voip" \
  --header "apns-push-type: voip" \
  --header "apns-priority: 10" \
  --header "apns-expiration: $((NOW + 30))" \
  --data "$BODY" \
  --write-out '\nHTTP %{http_code}\n' \
  "$HOST/3/device/$TOKEN"
