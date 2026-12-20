#!/usr/bin/env bash
# Smoke-test a Godot repo in B.M.O from CI: start a run, launch the game,
# wait, screenshot, report, stop. Fails when the run logged errors.
# Usage: BMO_URL=http://host:8070 BMO_TOKEN=... ./scripts/ci-smoke.sh <repo-url> [ref] [path]
# BMO_PLAYTEST=basic|advanced also playtests the game, and fails on blocker
# notes and on major notes that are new since the last run of this game.
# Needs curl and jq.
set -euo pipefail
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
failed_notes=0
if [ -n "${BMO_PLAYTEST:-}" ]; then
  call bmo_playtest "$(jq -cn --arg l "$BMO_PLAYTEST" '{level:$l}')" | jq -r '.content[0].text' >/dev/null
  for _ in $(seq 1 60); do
    fb=$(call bmo_feedback '{}')
    [ "$(echo "$fb" | jq -r '.structuredContent.playtest.state // "done"')" = "running" ] || break
    sleep 5
  done
  echo "$fb" | jq -r '.content[0].text'
  blockers=$(echo "$fb" | jq '[.structuredContent.by_kind[]?.notes[] | select(test("\\[blocker"))] | length')
  newmajor=$(echo "$fb" | jq --argjson new "$(echo "$fb" | jq -c '.structuredContent.since_last_run.new_notes // []')" \
    '[.structuredContent.by_kind[]?.notes[] | select(test("\\[(major|blocker)")) | capture("^#(?<n>[0-9]+)").n | tonumber | select(. as $n | $new | index($n))] | length')
  if [ "$blockers" != "0" ] || [ "$newmajor" != "0" ]; then
    echo "Playtest found $blockers blocker(s) and $newmajor new major note(s); see the dashboard link above."
    failed_notes=1
  fi
fi
report=$(call bmo_run_report '{}')
echo "$report" | jq -r '.content[0].text'
call bmo_stop_run '{}' >/dev/null
errors=$(echo "$report" | jq -r '.structuredContent.run.errors')
[ "$errors" = "0" ] || { echo "B.M.O logged $errors error(s); see the dashboard link above."; exit 1; }
[ "$failed_notes" = "0" ] || exit 1
