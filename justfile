default:
    @just --list

# --- Go backend (cmd/oxicloud) ----------------------------------------------

build:
    go build ./cmd/oxicloud

build-all:
    go build ./...

run:
    go run ./cmd/oxicloud

test:
    go test -count=1 ./cmd/... ./internal/...

test-one name:
    go test -count=1 ./cmd/... ./internal/... -run {{ name }}

vet:
    go vet ./...

check: vet build-all

# --- Docker -------------------------------------------------------------------

docker-build tag="oxicloud:dev":
    docker build \
        --build-arg OXICLOUD_VERSION="$(git describe --tags --always 2>/dev/null)" \
        --build-arg SOURCE_SHA="$(git rev-parse HEAD)" \
        --tag {{ tag }} \
        .

db:
    docker compose up -d postgres

db-down:
    docker compose down

test-docker-tags:
    @bash scripts/test-docker-publish-tags.sh

# --- SvelteKit frontend (frontend/) -------------------------------------------

fe-install:
    cd frontend && npm ci

fe-dev:
    cd frontend && npm run dev

fe-build:
    cd frontend && npm run build

fe-check:
    cd frontend && npm run check

fe-test:
    cd frontend && npm run test:unit

gen-fe-api:
    cd frontend && npm run gen:openapi
    cd frontend && npm run gen:asyncapi

frontend-check: front-design

front-design:
    node --test scripts/theme-tools.test.mjs
    node scripts/check-locales.mjs
    node scripts/check-dead-tokens.mjs
    node scripts/check-brand-drift.mjs

# --- Docs (VitePress, docs/) --------------------------------------------------

docs-install:
    cd docs && npm install

docs-dev: docs-install
    cd docs && npm run docs:dev

docs-build: docs-install
    cd docs && npm run docs:build

docs-specs: docs-install
    cd docs && npm run docs:specs

# --- Combined -----------------------------------------------------------------

dev:
    #!/usr/bin/env bash
    set -euo pipefail
    go run ./cmd/oxicloud &
    backend=$!
    trap 'kill $backend 2>/dev/null' EXIT INT TERM
    cd frontend && npm run dev

pre-pull-request: check test test-docker-tags frontend-check fe-check fe-test fe-build
