# B.M.O lab: the dashboard, the shared MCP endpoint and the run manager.
# The runner image (one per test run) is runner/Dockerfile.
FROM golang:1.24.9-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/bmo ./cmd/bmo

FROM alpine:3.20
# git clones the project for each run; nothing else runs here.
RUN apk add --no-cache ca-certificates tzdata git \
 && adduser -D -u 1000 bmo && mkdir -p /data && chown bmo:bmo /data
COPY --from=build /out/bmo /usr/local/bin/bmo
USER bmo
ENV BMO_DATA=/data HOME=/home/bmo
EXPOSE 8070
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8070/health || exit 1
ENTRYPOINT ["/usr/local/bin/bmo"]
