.DEFAULT_GOAL := help
SHELL := /bin/bash

TEST_DATABASE_URL ?= postgres://postgres@127.0.0.1:5432/evv_test?sslmode=disable
TEST_REDIS_ADDR   ?= 127.0.0.1:6379
VERSION           ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

## ---- Go ----

.PHONY: build
build: ## Build the API and fixture server into api/bin
	cd api && go build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/server ./cmd/server
	cd api && go build -trimpath -o bin/fixtureserver ./cmd/fixtureserver

.PHONY: test
test: ## Run Go unit tests (integration tests skip without a database)
	cd api && go test ./... -count=1

.PHONY: test-integration
test-integration: ## Run every Go test, including the PostgreSQL and Redis ones
	cd api && TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_REDIS_ADDR="$(TEST_REDIS_ADDR)" \
		go test ./... -count=1

.PHONY: test-race
test-race: ## Run the Go suite under the race detector
	cd api && TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_REDIS_ADDR="$(TEST_REDIS_ADDR)" \
		go test ./... -count=1 -race

.PHONY: cover
cover: ## Go coverage summary
	cd api && TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_REDIS_ADDR="$(TEST_REDIS_ADDR)" \
		go test ./... -coverprofile=coverage.out && go tool cover -func=coverage.out | tail -1

.PHONY: vet
vet: ## go vet
	cd api && go vet ./...

.PHONY: fmt
fmt: ## Format Go sources
	cd api && gofmt -w .

.PHONY: fmt-check
fmt-check: ## Fail if any Go source is unformatted
	@out=$$(cd api && gofmt -l .); \
	if [ -n "$$out" ]; then echo "unformatted files:"; echo "$$out"; exit 1; fi

## ---- Angular ----

.PHONY: web-install
web-install: ## Install front-end dependencies
	cd web && npm ci || (cd web && npm install)

.PHONY: web-build
web-build: ## Production build of the front end
	cd web && npm run build

.PHONY: web-test
web-test: ## Front-end unit tests, headless
	cd web && npm run test:ci

## ---- Stack ----

.PHONY: up
up: ## Start the whole stack with docker compose
	docker compose up --build -d

.PHONY: down
down: ## Stop the stack and drop volumes
	docker compose down -v

.PHONY: logs
logs: ## Tail API logs
	docker compose logs -f api

.PHONY: ingest
ingest: ## Trigger an ingest against the running API
	curl -sS -X POST http://localhost:8080/api/v1/ingest \
		-H "Idempotency-Key: make-$$(date +%s)" -d '{}' | head -c 2000; echo

.PHONY: remit
remit: ## Read the sample 835 and print the worklist (no database needed)
	cd api && go run ./cmd/remit -file internal/edi/testdata/sample.835

.PHONY: fixtures
fixtures: ## Regenerate the 835 test fixtures
	cd api/internal/edi/testdata && python3 gen.py

.PHONY: check
check: fmt-check vet test-integration web-test ## Everything CI runs
