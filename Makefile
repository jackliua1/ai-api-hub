GO ?= go
COMPOSE := docker compose -f deploy/docker-compose.yml

.PHONY: run test lint build migrate compose-up compose-down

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
