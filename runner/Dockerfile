# B.M.O runner: one throwaway container per test run.
# Godot + a virtual display (Xvfb) + a browser view (noVNC) + Godot MCP
# Runtime, driven by bmo-runner on :7070. Build from the repo root:
#   docker build -f runner/Dockerfile -t bmo-runner:4.7.2 .
# The .NET runner, for C# games (Godot's .NET build plus the .NET SDKs):
#   docker build -f runner/Dockerfile --build-arg GODOT_DOTNET=1 -t bmo-runner:4.7.2-dotnet .
FROM golang:1.24.9-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/bmo-runner ./cmd/bmo-runner

FROM node:22.21.1-bookworm-slim
ARG GODOT_VERSION=4.7.2
ARG GODOT_MCP_RUNTIME_VERSION=4.0.1
# 1 = Godot's .NET build and the .NET SDKs, for C# games.
ARG GODOT_DOTNET=0
ARG DOTNET_SDKS="8.0.428 10.0.404"
COPY runner/ca/ /usr/local/share/ca-certificates/bmo/
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl unzip git \
      xvfb x11vnc novnc websockify \
      xdotool x11-apps x11-xserver-utils ffmpeg \
      libgl1 libgl1-mesa-dri libegl1 libvulkan1 mesa-vulkan-drivers \
      libxcursor1 libxinerama1 libxrandr2 libxi6 libxkbcommon0 \
      libasound2 libpulse0 libfontconfig1 fonts-dejavu-core \
 && update-ca-certificates \
 && rm -rf /var/lib/apt/lists/*
ENV NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt
RUN if [ "$GODOT_DOTNET" = "1" ]; then \
      apt-get update && apt-get install -y --no-install-recommends libicu72 && rm -rf /var/lib/apt/lists/* \
      && curl -fsSL -o /tmp/dotnet-install.sh https://dot.net/v1/dotnet-install.sh \
      && for v in $DOTNET_SDKS; do bash /tmp/dotnet-install.sh --version "$v" --install-dir /usr/share/dotnet --no-path; done \
      && ln -s /usr/share/dotnet/dotnet /usr/local/bin/dotnet && rm /tmp/dotnet-install.sh \
      && curl -fsSL -o /tmp/godot.zip \
        "https://github.com/godotengine/godot/releases/download/${GODOT_VERSION}-stable/Godot_v${GODOT_VERSION}-stable_mono_linux_x86_64.zip" \
      && unzip -q /tmp/godot.zip -d /tmp/godot \
      && mv /tmp/godot/Godot_v${GODOT_VERSION}-stable_mono_linux_x86_64 /opt/godot \
      && ln -s /opt/godot/Godot_v${GODOT_VERSION}-stable_mono_linux.x86_64 /usr/local/bin/godot; \
    else \
      curl -fsSL -o /tmp/godot.zip \
        "https://github.com/godotengine/godot/releases/download/${GODOT_VERSION}-stable/Godot_v${GODOT_VERSION}-stable_linux.x86_64.zip" \
      && unzip -q /tmp/godot.zip -d /tmp/godot \
      && mv /tmp/godot/Godot_v${GODOT_VERSION}-stable_linux.x86_64 /usr/local/bin/godot; \
    fi \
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
ENV GODOT_PATH=/usr/local/bin/godot BMO_WORK=/work HOME=/home/node \
    DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_NOLOGO=1 DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1
# .NET runner: build a small C# project once, so Godot's own NuGet packages
# are in the cache and C# games build with the run's network off.
COPY --chown=node:node runner/csharp-warm /tmp/warm
RUN if [ "$GODOT_DOTNET" = "1" ]; then \
      cd /tmp/warm && sed -i "s|Godot.NET.Sdk/[0-9.]*|Godot.NET.Sdk/${GODOT_VERSION}|" BmoWarm.csproj && \
      godot --headless --path . --build-solutions --quit >/tmp/warm.log 2>&1; \
      ls /home/node/.nuget/packages | grep -qi godot.net.sdk || (cat /tmp/warm.log; exit 1); \
      rm -rf /tmp/warm /tmp/warm.log; \
    else rm -rf /tmp/warm; fi
LABEL org.opencontainers.image.title="bmo-runner" bmo.godot="${GODOT_VERSION}" bmo.dotnet="${GODOT_DOTNET}"
EXPOSE 7070 6080
HEALTHCHECK --interval=10s --timeout=3s CMD curl -fs http://127.0.0.1:7070/health || exit 1
ENTRYPOINT ["/usr/local/bin/bmo-runner"]
