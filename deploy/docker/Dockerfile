# Axon Multi-Stage Production Container Image
#
# Build:
#   docker build -f deploy/docker/Dockerfile -t axon:latest .
#
# Run:
#   docker run -d --name axon -p 7788:7788 -v axon-data:/home/axon/.axon axon:latest
#
# Initialize official Feishu / Lark Bot inside container (optional):
#   docker exec -it axon axon feishu setup --qr

FROM --platform=$BUILDPLATFORM node:22-bookworm-slim AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.23-bookworm AS go-builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG AXON_VERSION="0.1.0"
ARG AXON_COMMIT="docker"
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web-builder /src/web/dist ./web/dist
RUN set -eux; \
    BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"; \
    LDFLAGS="-s -w -X github.com/TyrantLucifer/axon/internal/version.Version=${AXON_VERSION} -X github.com/TyrantLucifer/axon/internal/version.Commit=${AXON_COMMIT} -X github.com/TyrantLucifer/axon/internal/version.BuildTime=${BUILD_TIME}"; \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" go build -trimpath -buildvcs=false -ldflags "${LDFLAGS}" -o /out/axond ./cmd/axond; \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" go build -trimpath -buildvcs=false -ldflags "${LDFLAGS}" -o /out/axon ./cmd/axon

FROM debian:12-slim
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      bash \
      ca-certificates \
      curl \
      git \
      qrencode \
      tar; \
    rm -rf /var/lib/apt/lists/*

RUN useradd -m -s /bin/bash axon

USER axon
WORKDIR /home/axon

COPY --from=go-builder --chown=axon:axon /out/axon /home/axon/.local/bin/axon
COPY --from=go-builder --chown=axon:axon /out/axond /home/axon/.local/bin/axond
RUN chmod 0755 /home/axon/.local/bin/axon /home/axon/.local/bin/axond \
    && mkdir -p /home/axon/.axon

ENV PATH="/home/axon/.local/bin:${PATH}"
ENV AXON_DATA_DIR="/home/axon/.axon"

VOLUME ["/home/axon/.axon"]
EXPOSE 7788

HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fsS http://127.0.0.1:7788/healthz || exit 1

ENTRYPOINT ["/home/axon/.local/bin/axond"]
CMD ["--data-dir", "/home/axon/.axon", "--listen", "0.0.0.0:7788"]
