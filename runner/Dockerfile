# B.M.O runner: one throwaway container per test run.
# Godot + a virtual display (Xvfb) + a browser view (noVNC) + Godot MCP
# Runtime, driven by bmo-runner on :7070. Build from the repo root:
#   docker build -f runner/Dockerfile -t bmo-runner:4.7.2 .
FROM golang:1.24.9-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/bmo-runner ./cmd/bmo-runner

FROM node:22.21.1-bookworm-slim
ARG GODOT_VERSION=4.7.2
ARG GODOT_MCP_RUNTIME_VERSION=4.0.1
COPY runner/ca/ /usr/local/share/ca-certificates/bmo/
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl unzip git \
      xvfb x11vnc novnc websockify \
      libgl1 libgl1-mesa-dri libegl1 libvulkan1 mesa-vulkan-drivers \
      libxcursor1 libxinerama1 libxrandr2 libxi6 libxkbcommon0 \
      libasound2 libpulse0 libfontconfig1 fonts-dejavu-core \
 && update-ca-certificates \
 && rm -rf /var/lib/apt/lists/*
ENV NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt
RUN curl -fsSL -o /tmp/godot.zip \
      "https://github.com/godotengine/godot/releases/download/${GODOT_VERSION}-stable/Godot_v${GODOT_VERSION}-stable_linux.x86_64.zip" \
 && unzip -q /tmp/godot.zip -d /tmp/godot \
 && mv /tmp/godot/Godot_v${GODOT_VERSION}-stable_linux.x86_64 /usr/local/bin/godot \
 && rm -rf /tmp/godot /tmp/godot.zip \
 && npm install -g --no-fund --no-audit godot-mcp-runtime@${GODOT_MCP_RUNTIME_VERSION} \
 && npm cache clean --force
# No sound card in a container: send audio nowhere instead of failing.
RUN printf 'pcm.!default { type null }\nctl.!default { type hw card 0 }\n' > /etc/asound.conf
COPY --from=build /out/bmo-runner /usr/local/bin/bmo-runner
COPY runner/demo /opt/bmo/demo
COPY runner/probe/bmo_probe.gd /opt/bmo/bmo_probe.gd
# Runs as the image's unprivileged node user (uid 1000), never root.
RUN mkdir -p /work && chown node:node /work
USER node
ENV GODOT_PATH=/usr/local/bin/godot BMO_WORK=/work HOME=/home/node
LABEL org.opencontainers.image.title="bmo-runner" bmo.godot="${GODOT_VERSION}"
EXPOSE 7070 6080
HEALTHCHECK --interval=10s --timeout=3s CMD curl -fs http://127.0.0.1:7070/health || exit 1
ENTRYPOINT ["/usr/local/bin/bmo-runner"]
