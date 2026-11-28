# bmo-docker: B.M.O's own rootless Docker, plus bmo-governor.
#
# Rootless Docker without systemd ignores --cpus/--memory/--pids-limit. This
# image starts as root only to set up cgroup v2 nesting and start
# bmo-governor (which gives every container limits that follow the load), then
# runs Docker itself as the unprivileged `rootless` user, as before.
FROM golang:1.24.9-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/bmo-governor ./cmd/bmo-governor

FROM docker:29.9.2-dind-rootless
USER root
RUN apk add --no-cache su-exec=0.3-r0
COPY --from=build /out/bmo-governor /usr/local/bin/bmo-governor
COPY docker/start.sh /usr/local/bin/bmo-docker-start
RUN chmod 0755 /usr/local/bin/bmo-docker-start
ENTRYPOINT ["/usr/local/bin/bmo-docker-start"]
