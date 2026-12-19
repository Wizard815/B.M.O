#!/usr/bin/env bash
# Run a B.M.O test plan from a Forgejo (or GitHub) runner and wait for it.
# Usage: BMO_URL=http://bmo:8070 BMO_TOKEN=... ./scripts/bmo-plan.sh "<plan name or id>" [ref] [build-link]
# ref: the branch or commit to test (in a workflow: ${{ github.sha }}).
# build-link: an exported build to test instead of the plan's (optional).
# Exit codes: 0 passed or only minor/major notes, 1 blocker notes,
# 2 the plan run failed (the lab broke), 3 timed out (BMO_WAIT_MIN, default 60).
# Needs curl and jq.
set -euo pipefail
plan="${1:?plan name or id}" ref="${2:-}" build="${3:-}"
: "${BMO_URL:?set BMO_URL}" "${BMO_TOKEN:?set BMO_TOKEN}"
wait_min="${BMO_WAIT_MIN:-60}"
api() { curl -fsS -H "Authorization: Bearer $BMO_TOKEN" -H "Content-Type: application/json" "$@"; }
enc=$(jq -rn --arg p "$plan" '$p|@uri')
run=$(api -X POST "$BMO_URL/api/plans/$enc/run" \
  --data "$(jq -cn --arg r "$ref" --arg b "$build" '{ref:$r,build:$b,by:"runner"}')")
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
echo "$r" | jq -r '"Result: \(.result), \(.notes) new notes, \(.blockers) blockers",
  (.tests[] | "- \(.level): \(.state), \(.found) new notes" + (if .error then " (\(.error))" else "" end) + (if .steps then "\n  " + (.steps | join("\n  ")) else "" end)),
  (.log[] | "  " + .)'
[ "$state" = "failed" ] && exit 2
[ "$(echo "$r" | jq -r .blockers)" -gt 0 ] && exit 1
exit 0
