#!/usr/bin/env bash
# A station: a temporary second B.M.O, built from any git ref, next to the live
# one. Its own data, login and port. Run it on the server, as root.
#   scripts/station.sh up <name> <ref>   build and start (ref: branch or commit)
#   scripts/station.sh list
#   scripts/station.sh down <name>       remove it; its results are kept
#   scripts/station.sh reap              down every station past its end time
set -euo pipefail

SRC=${STATION_SRC:-$(cd "$(dirname "$0")/.." && pwd)}   # git checkout to build from
LIVE=${STATION_LIVE:-bmo}                               # live container to copy settings from
ROOT=${STATION_ROOT:-/mnt/user/appdata/bmo-stations}
HOURS=${STATION_HOURS:-24}
PORTS=${STATION_PORTS:-"8700 8719"}
NET=${STATION_NET:-ai_net}

die() { echo "station: $*" >&2; exit 1; }
check_name() { [[ ${1:-} =~ ^[a-z0-9][a-z0-9-]{0,30}$ ]] || die "name: small letters, numbers and dashes"; }
cname() { echo "bmo-station-$1"; }

# Only containers this script made.
ours() { [ "$(docker inspect -f '{{index .Config.Labels "station"}}' "$1" 2>/dev/null)" = bmo ]; }

free_port() {
  local p lo hi used
  read -r lo hi <<<"$PORTS"
  used=$( { ss -Htln | awk '{print $4}'; docker ps -a --format '{{.Label "station.port"}}'; } )
  for ((p = lo; p <= hi; p++)); do
    grep -qE "(^|:)$p\$" <<<"$used" || { echo "$p"; return; }
  done
  die "no free port in $PORTS"
}

up() {
  local name=${1:-} ref=${2:-} c dir commit port token url
  check_name "$name"
  [ -n "$ref" ] || die "which branch or commit?"
  c=$(cname "$name") dir=$ROOT/$name
  reap
  ! docker inspect "$c" >/dev/null 2>&1 || die "$c already exists"
  [ ! -e "$dir" ] || die "$dir already exists"
  commit=$(git -C "$SRC" rev-parse --verify --quiet "$ref^{commit}") || die "no commit '$ref' in $SRC"
  # Without this switch a copy closes the live B.M.O's runs when it starts.
  git -C "$SRC" grep -q BMO_SWEEP "$commit" -- cmd ||
    die "$ref has no BMO_SWEEP switch: starting it would close the live B.M.O's runs. Merge main into it first."

  git -C "$SRC" archive "$commit" | docker build -t "bmo-station:$name" -

  port=$(free_port)
  token=$(openssl rand -hex 24)
  url=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$LIVE" | sed -n 's/^BMO_PUBLIC_URL=//p')
  url=$(sed -E 's#(:[0-9]+)?/*$##' <<<"${url:-http://localhost}"):$port

  mkdir -p "$dir/data"
  chown 1000:1000 "$dir/data"
  (
    umask 077
    # The live settings, minus its logins, address, data and anything that
    # posts outside B.M.O.
    docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$LIVE" |
      grep -E '^(BMO_|TZ=)' |
      grep -vE '^BMO_(TOKEN|READ_TOKEN|PUBLIC_URL|DATA|DOCKER_HOST|RUN_HOST|SWEEP|ISSUE_TOKEN|FIX_[A-Z0-9_]*)=' >"$dir/env"
    printf 'BMO_TOKEN=%s\nBMO_PUBLIC_URL=%s\nBMO_SWEEP=off\n' "$token" "$url" >>"$dir/env"
  )
  echo "$commit" >"$dir/commit"

  docker run -d --name "$c" --env-file "$dir/env" --network "$NET" \
    -p "$port:8070" -v "$dir/data:/data" --cpus 1 --memory 512m \
    --label station=bmo --label "station.port=$port" \
    --label "station.ends=$(($(date +%s) + HOURS * 3600))" "bmo-station:$name" >/dev/null

  echo "station $name: $url  (commit ${commit:0:7}, ends in ${HOURS}h)"
  echo "login: $token"
}

down() {
  local name=${1:-} c dir keep
  check_name "$name"
  c=$(cname "$name") dir=$ROOT/$name
  if docker inspect "$c" >/dev/null 2>&1; then
    ours "$c" || die "$c was not made by this script"
    docker stop -t 20 "$c" >/dev/null
    docker rm "$c" >/dev/null
  fi
  docker rmi "bmo-station:$name" >/dev/null 2>&1 || true
  if [ -d "$dir" ]; then
    rm -f -- "$dir/env" # its keys
    keep=$ROOT/results/$name-$(date +%Y%m%d-%H%M%S)
    mkdir -p "$ROOT/results"
    mv -- "$dir" "$keep"
    echo "removed station $name; results kept in $keep"
  fi
}

list() {
  docker ps -a --filter label=station=bmo \
    --format '{{.Names}}\t{{.Status}}\tport {{.Label "station.port"}}'
}

reap() {
  local c ends
  for c in $(docker ps -a --filter label=station=bmo --format '{{.Names}}'); do
    ends=$(docker inspect -f '{{index .Config.Labels "station.ends"}}' "$c")
    if [ "$ends" -le "$(date +%s)" ]; then down "${c#bmo-station-}"; fi
  done
}

case ${1:-} in
  up) up "${2:-}" "${3:-}" ;;
  down) down "${2:-}" ;;
  list) list ;;
  reap) reap ;;
  *) sed -n '2,7p' "$0"; exit 1 ;;
esac
