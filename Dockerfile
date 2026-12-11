# syntax=docker/dockerfile:1
# Multi-stage build: golang:1.22 builder → debian:bookworm-slim runtime,
# non-root `app` user, server binary at /app/server (plan Task 1).

FROM golang:1.22 AS builder
WORKDIR /src

# Module proxy is a build arg so restricted networks can point the builder at
# a mirror (--build-arg GOPROXY=https://goproxy.cn) instead of the default.
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}

# Cache module downloads separately from source changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server \
    && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate

FROM debian:bookworm-slim

# ca-certificates for TLS, curl for the container healthcheck.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system app \
    && useradd --system --gid app --home-dir /app --no-create-home app

WORKDIR /app
COPY --from=builder /out/server /app/server
COPY --from=builder /out/migrate /app/migrate
RUN mkdir -p /app/uploads && chown app:app /app/uploads

USER app

EXPOSE 8080

# The Compose `migrate` service overrides this with ["/app/migrate"].
CMD ["/app/server"]
