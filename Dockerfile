# Build stage — compile Go server binary
FROM golang:1.25-bookworm AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown

# No cgo: the Opus codec (github.com/godeps/opus) runs the codec as WebAssembly
# through wazero, a pure-Go runtime, so there is no libopus to link against.
# This yields a statically linked binary and keeps libopus out of both stages.
#
# Build metadata for GET /version. The build context has no .git, so the binary
# cannot read its commit from VCS stamping; pass it in instead, e.g.
#   --build-arg COMMIT=$(git rev-parse HEAD) --build-arg VERSION=v0.1.0
#   --build-arg BUILD_DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# Left empty, /version reports "dev" and "unknown".
ARG VERSION=""
ARG COMMIT=""
ARG BUILD_DATE=""
RUN CGO_ENABLED=0 GOOS=linux go build \
    -ldflags "-X 'main.version=${VERSION}' -X 'main.commit=${COMMIT}' -X 'main.date=${BUILD_DATE}'" \
    -o /server .

# Run stage — Node.js base for TypeScript plugins; Python added for Python plugins
FROM node:22-bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    python3 python3-pip python3-venv \
    && rm -rf /var/lib/apt/lists/*

# Create a Python venv with the plugin SDK installed from PyPI.
# Prepend its bin/ to PATH so the server's `python3` subprocess uses it.
RUN python3 -m venv /opt/plugin-venv && \
    /opt/plugin-venv/bin/pip install --no-cache-dir streamcore-plugin
ENV PATH="/opt/plugin-venv/bin:$PATH"

# Install tsx globally so `npx tsx` works for TypeScript plugins
RUN npm install -g tsx

# Copy Go server binary
COPY --from=builder /server /server

# Copy plugins and skills
COPY plugins /plugins

# Install npm dependencies for each TypeScript plugin. The loop only reports the
# last iteration's status, so exit on the first failure or a broken plugin
# earlier in the list ships without its dependencies.
RUN for dir in /plugins/plugins/*/; do \
      if [ -f "$dir/package.json" ]; then \
        echo "npm install: $dir" && \
        (cd "$dir" && npm install --omit=dev) || exit 1; \
      fi; \
    done

# Install pip dependencies for each Python plugin (if requirements.txt exists)
RUN for dir in /plugins/plugins/*/; do \
      if [ -f "$dir/requirements.txt" ]; then \
        echo "pip install: $dir" && \
        pip install --no-cache-dir -r "$dir/requirements.txt" || exit 1; \
      fi; \
    done

# Signalling (WHIP + DataChannel)
EXPOSE 8080

# Built-in STUN/TURN (internal/turn), active when server.public_ip and
# server.turn_secret are set. It binds UDP and TCP 3478 and relays media on
# UDP 50001-60000 — publish these too, or run with --network host.
EXPOSE 3478/udp
EXPOSE 3478/tcp
EXPOSE 50001-60000/udp

ENTRYPOINT ["/server"]
