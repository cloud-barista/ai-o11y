# Build stage.
#
# The Go version is pinned to the one in go.mod rather than to "latest", so that
# a rebuild months from now produces the binary this was verified with.
FROM golang:1.26.12-alpine AS build

WORKDIR /src

# Dependencies are copied on their own so that editing source does not re-download
# the module cache on every rebuild.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

# CGO is off so the binary runs on a base image with no libc.
RUN --mount=type=cache,target=/go/pkg/mod CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ai-o11y-server ./cmd/ai-o11y-server

# Collector stage: the collector VMs download from ai-o11y
# (/aio11y/agent/binary/<platform>), built with the OpenTelemetry Collector
# Builder from otelcol/ for each platform a VM may run.
FROM golang:1.26.12-alpine AS otelcol

RUN apk add --no-cache git
RUN GOBIN=/usr/local/bin go install go.opentelemetry.io/collector/cmd/builder@v0.164.0

WORKDIR /src/otelcol
COPY otelcol/ ./
RUN --mount=type=cache,target=/go/pkg/mod builder --config builder-config.yaml --skip-compilation
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build cd _build && for arch in amd64 arm64; do \
      CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags="-s -w" \
        -o /out/linux-$arch/aio11y-otelcol . ; \
    done

# Runtime stage.
#
# alpine rather than scratch: the service reaches the metrics backend and the
# inventories over TLS and needs the CA bundle.
FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata

RUN adduser -D -u 10001 aio11y
COPY --from=build /out/ai-o11y-server /usr/local/bin/ai-o11y-server
COPY --from=otelcol /out /usr/share/aio11y/otelcol
USER aio11y
EXPOSE 8094

CMD ["/usr/local/bin/ai-o11y-server"]
