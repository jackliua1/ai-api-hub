GO ?= go
COMPOSE := docker compose -f deploy/docker-compose.yml
COMPOSE_PROD := docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.prod.yml

.PHONY: run test lint build migrate compose-up compose-down compose-acceptance \
	compose-prod-up compose-prod-down backup

# Start the gateway locally (requires DATABASE_URL/REDIS_ADDR/JWT_SECRET/ENCRYPT_KEY).
run:
	$(GO) run ./cmd/server

test:
	$(GO) test ./...

# gofmt + go vet; CI additionally runs golangci-lint (design section 8).
lint:
	@fmt_out="$$(gofmt -l .)"; if [ -n "$$fmt_out" ]; then \
		echo "gofmt needed on:"; echo "$$fmt_out"; exit 1; \
	fi
	$(GO) vet ./...

build:
	$(GO) build -o bin/server ./cmd/server
	$(GO) build -o bin/migrate ./cmd/migrate

# Apply migrations locally against DATABASE_URL; add ARG="--seed-admin" to seed.
migrate:
	$(GO) run ./cmd/migrate $(ARG)

compose-up:
	$(COMPOSE) up -d --build

compose-down:
	$(COMPOSE) down

# Production stack (TLS): web on 80/443 via deploy/docker-compose.prod.yml.
# First-time setup (self-signed bootstrap cert, acme.sh issuance) and ops
# procedures: docs/deployment.md sections 2-4.
compose-prod-up:
	$(COMPOSE_PROD) up -d --build

compose-prod-down:
	$(COMPOSE_PROD) down

# One-shot pg_dump of the running stack (design section 7); daily retention
# and optional off-host upload are configured in deploy/.env.
backup:
	./deploy/backup.sh

# M1 Docker acceptance (plan Task 8): bring up the dependencies, migrate,
# start the gateway and the web placeholder, then probe both infrastructure
# endpoints. Volumes survive; `make compose-down` stops everything.
compose-acceptance:
	$(COMPOSE) up -d postgres redis
	$(COMPOSE) run --rm migrate
	$(COMPOSE) up -d --build gateway web
	@echo "waiting for the gateway to become healthy..."
	@sleep 10
	curl -fsS http://127.0.0.1:$${WEB_PORT:-8081}/healthz && echo
	curl -fsS http://127.0.0.1:$${WEB_PORT:-8081}/readyz && echo
