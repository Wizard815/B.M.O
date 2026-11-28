#!/usr/bin/env bash
# Smoke-test a Godot repo in B.M.O from CI: start a run, launch the game,
# wait, screenshot, report, stop. Fails when the run logged errors.
# Usage: BMO_URL=http://host:8070 BMO_TOKEN=... ./scripts/ci-smoke.sh <repo-url> [ref] [path]
# Needs curl and jq; installs jq first when it runs as root on Debian/Ubuntu or
# Alpine (Forgejo's default job image has curl but no jq).
set -euo pipefail
if ! command -v jq >/dev/null; then
  if [ "$(id -u)" = 0 ] && command -v apt-get >/dev/null; then
    apt-get update -qq >/dev/null && apt-get install -y -qq jq >/dev/null
  elif [ "$(id -u)" = 0 ] && command -v apk >/dev/null; then
    apk add --no-cache -q jq
  else
    echo "ci-smoke.sh needs jq: install it in the job image first." >&2; exit 1
  fi
fi
repo="${1:?repo URL}" ref="${2:-}" path="${3:-}"
: "${BMO_URL:?set BMO_URL}" "${BMO_TOKEN:?set BMO_TOKEN}"
sid="" n=0
rpc() { # method params-json -> result json
  n=$((n + 1))
  local hdr; hdr=$(mktemp)
  local body
  body=$(curl -fsS -D "$hdr" -X POST "$BMO_URL/mcp" \
    -H "Authorization: Bearer $BMO_TOKEN" -H "Content-Type: application/json" \
    ${sid:+-H "Mcp-Session-Id: $sid"} \
    --data "$(jq -cn --arg m "$1" --argjson p "$2" --argjson id "$n" '{jsonrpc:"2.0",id:$id,method:$m,params:$p}')")
  sid=$(awk -F': ' 'tolower($1)=="mcp-session-id"{print $2}' "$hdr" | tr -d '\r') ; rm -f "$hdr"
  echo "$body" | jq -c '.result'
}
call() { rpc tools/call "$(jq -cn --arg n "$1" --argjson a "$2" '{name:$n,arguments:$a}')"; }

rpc initialize '{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"forgejo-ci","version":"1"}}' >/dev/null
start=$(call bmo_start_run "$(jq -cn --arg r "$repo" --arg f "$ref" --arg p "$path" '{repo:$r,ref:$f,path:$p,label:"CI smoke"}')")
echo "$start" | jq -r '.content[0].text'
[ "$(echo "$start" | jq -r '.isError // false')" = "false" ] || exit 1
call run_project '{"profiling":true}' | jq -r '.content[0].text'
sleep 5
call take_screenshot '{"responseMode":"path_only"}' | jq -r '.content[0].text' >/dev/null
report=$(call bmo_run_report '{}')
echo "$report" | jq -r '.content[0].text'
call bmo_stop_run '{}' >/dev/null
errors=$(echo "$report" | jq -r '.structuredContent.run.errors')
[ "$errors" = "0" ] || { echo "B.M.O logged $errors error(s); see the dashboard link above."; exit 1; }
