#!/usr/bin/env bash
# Register B.M.O's Forgejo runner (forgeplay-1 by default) and write its config.
# Run on the Unraid host, from the repo root, after `docker compose up -d` and
# ./scripts/build-runner.sh. Then: docker compose --profile runner up -d
#
# It registers the runner with the shared-secret method through the Forgejo
# container's CLI (docker exec), so it needs access to Unraid's Docker; the
# runner itself never gets it. Settings come from .env (see .env.example):
#   BMO_DIR, BMO_FORGEPLAY_NAME, BMO_FORGEJO_URL, BMO_FORGEJO_CONTAINER,
#   BMO_FORGEPLAY_LABEL, BMO_RUNNER_IMAGE
# Run again with --force to re-register (for example after changing the label).
set -euo pipefail
cd "$(dirname "$0")/.."

envval() { # KEY DEFAULT: read one value from .env without sourcing it
  local v=""
  [ -f .env ] && v=$(grep -E "^$1=" .env | tail -n1 | cut -d= -f2- | tr -d '\r') || true
  echo "${v:-$2}"
}
dir="$(envval BMO_DIR /mnt/cache/appdata/_data/bmo)/forgeplay"
name=$(envval BMO_FORGEPLAY_NAME forgeplay-1)
url=$(envval BMO_FORGEJO_URL http://192.168.20.5:3030/)
fj=$(envval BMO_FORGEJO_CONTAINER Forgejo)
label=$(envval BMO_FORGEPLAY_LABEL godot)
image=$(envval BMO_RUNNER_IMAGE bmo-runner:4.7.2)
cfg="$dir/runner-config.yml"

if [ -f "$cfg" ] && [ "${1:-}" != "--force" ]; then
  echo "$cfg already exists; use --force to register $name again."
  exit 0
fi
mkdir -p "$dir"
secret=$(od -An -tx1 -N20 /dev/urandom | tr -d ' \n')
uuid=$(docker exec -u git "$fj" forgejo forgejo-cli actions register --name "$name" --labels "$label" --secret "$secret")

umask 077
cat > "$cfg" <<EOF
# Forgejo runner "$name" for B.M.O, written by scripts/setup-forgeplay.sh.
# Jobs run inside bmo-docker (rootless, B.M.O's own Docker), never on Unraid's.
log:
  level: info
runner:
  capacity: 1
  timeout: 1h
  shutdown_timeout: 10m
  fetch_interval: 2s
cache:
  # The cache server would live in this container, which jobs in bmo-docker
  # can't reach; leave it off.
  enabled: false
container:
  network: ""
  privileged: false
  # CPU, memory and process limits come from bmo-governor, like B.M.O's runs:
  # a typical player's PC to start, growing to the cap while a job is pegged
  # (docs/resources.md). Jobs run as root inside the job container so checkout
  # and apt-get work; in rootless Docker that root is uid 1000 on Unraid.
  options: "--user 0:0 --security-opt no-new-privileges"
  valid_volumes: []
  # Jobs never get a Docker socket.
  docker_host: "-"
  force_pull: false
server:
  connections:
    forgejo:
      url: $url
      uuid: $uuid
      token: $secret
      labels:
        - $label:docker://$image
EOF
chown 1000:1000 "$cfg" 2>/dev/null || true
echo "Registered $name (label: $label, image: $image) with $url."
echo "Start it: docker compose --profile runner up -d"
