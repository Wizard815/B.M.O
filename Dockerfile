# B.M.O in one image: the lab (dashboard, shared MCP endpoint, run manager)
# and its own rootless Docker, where test runs live. Runs never touch
# Unraid's Docker. The runner image (one per test run) is runner/Dockerfile.
FROM golang:1.24.9-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/bmo ./cmd/bmo

# Rootless Docker 29.9.2 (Alpine, with git for cloning projects). Everything
# runs as its user rootless (uid 1000), the same uid the lab always used, so
# existing /data keeps working.
FROM docker:29.9.2-dind-rootless
USER root
RUN apk add --no-cache ca-certificates tzdata \
 && mkdir -p /data /run/bmo-docker && chown rootless:rootless /data /run/bmo-docker \
 && chmod 700 /run/bmo-docker
COPY --from=build /out/bmo /usr/local/bin/bmo
COPY deploy/entrypoint.sh /usr/local/bin/bmo-entrypoint
# The demo game's files, so the step picker can read it (it runs in the runner).
COPY runner/demo /usr/share/bmo/demo
USER rootless
ENV BMO_DATA=/data \
    XDG_RUNTIME_DIR=/run/bmo-docker \
    DOCKER_HOST=unix:///run/bmo-docker/docker.sock \
    BMO_DOCKER_HOST=unix:///run/bmo-docker/docker.sock \
    BMO_RUN_HOST=localhost \
    DOCKER_TLS_CERTDIR=
EXPOSE 8070
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s CMD wget -qO- http://127.0.0.1:8070/health || exit 1
ENTRYPOINT ["/usr/local/bin/bmo-entrypoint"]
