#!/usr/bin/env bash
# Run a B.M.O test plan from a Forgejo (or GitHub) runner and wait for it.
# Usage: BMO_URL=http://bmo:8070 BMO_TOKEN=... ./scripts/bmo-plan.sh "<plan name or id>" [repo] [ref] [folder]
# A plan is a preset (tests, hardware, rounds); this picks the game:
# repo: the game's git URL (in a workflow: ${{ github.server_url }}/${{ github.repository }}).
# ref: the branch or commit to test (in a workflow: ${{ github.sha }}).
# folder: the folder with project.godot, if not the top of the repo.
# BMO_BUILD=<link or upload:id> tests an exported build instead of a repo.
# BMO_TODO / BMO_GOAL fill a to-do test or vision goal the plan left empty.
# Exit codes: 0 passed or only minor/major notes, 1 blocker notes,
# 2 the plan run failed (the lab broke), 3 timed out (BMO_WAIT_MIN, default 60).
# Needs curl and jq.
set -euo pipefail
plan="${1:?plan name or id}" repo="${2:-}" ref="${3:-}" folder="${4:-}" build="${BMO_BUILD:-}"
: "${BMO_URL:?set BMO_URL}" "${BMO_TOKEN:?set BMO_TOKEN}"
wait_min="${BMO_WAIT_MIN:-60}"
api() { curl -fsS -H "Authorization: Bearer $BMO_TOKEN" -H "Content-Type: application/json" "$@"; }
enc=$(jq -rn --arg p "$plan" '$p|@uri')
run=$(api -X POST "$BMO_URL/api/plans/$enc/run" \
  --data "$(jq -cn --arg repo "$repo" --arg r "$ref" --arg p "$folder" --arg b "$build" --arg t "${BMO_TODO:-}" --arg g "${BMO_GOAL:-}" \
    '{repo:$repo,ref:$r,path:$p,build:$b,todo:$t,goal:$g,by:"runner"}')")
id=$(echo "$run" | jq -r .id)
echo "B.M.O plan run $id queued ($BMO_URL/#/plans)"
end=$(( $(date +%s) + wait_min * 60 ))
while :; do
  r=$(api "$BMO_URL/api/plan-runs/$id")
  state=$(echo "$r" | jq -r .result)
  case "$state" in queued|running) ;; *) break ;; esac
  if [ "$(date +%s)" -ge "$end" ]; then echo "still $state after $wait_min min"; exit 3; fi
  sleep 10
done
echo "$r" | jq -r '"Result on \(.game): \(.result), \(.notes) new notes, \(.blockers) blockers",
  (.tests[] | "- \(.level): \(.state), \(.found) new notes" + (if .error then " (\(.error))" else "" end) + (if .steps then "\n  " + (.steps | join("\n  ")) else "" end)
    + (if .feedback then "\n  " + ([.feedback[] | "[\(.severity)] \(.kind): \(.text)"] | join("\n  ")) else "" end)),
  (.log[] | "  " + .)'
[ "$state" = "failed" ] && exit 2
[ "$(echo "$r" | jq -r .blockers)" -gt 0 ] && exit 1
exit 0
