# collab-editor developer commands. Run `make setup` once after cloning.
#
#   make setup   install Go and (when frontend/ exists) npm dependencies
#   make testdb  start the throwaway PostgreSQL 16 cluster in .pgtest/ (port PGTEST_PORT)
#   make test    run the backend tests with the race detector against it, then the frontend tests
#   make dev     run the backend on PORT (default 8080) and the Vite dev server
#   make e2e     run the browser flows (Playwright) against the throwaway database
#   make testdb-stop / testdb-reset  stop or wipe the local cluster
#   make test-scripts  test the scripts above (uses its own cluster on port 54339)
#   make test-pgbouncer  backend tests through PgBouncer in transaction mode and
#                      a replica stop under load (Docker, Helm;
#                      scripts/pgbouncer-test.sh, #186, #234)
#   make up / down     run the app image and PostgreSQL with docker compose
#                      (.env with random secrets is created on first use)
#   make image   build the container image collab-editor:local
#
# PGTEST_PORT (default 54330) moves the local cluster; the scripts and the test
# database URL follow it.

SHELL := /bin/bash
PGTEST_PORT ?= 54330
export PGTEST_PORT
TEST_DATABASE_URL ?= postgres://test@localhost:$(PGTEST_PORT)/collab?sslmode=disable

.PHONY: setup testdb testdb-stop testdb-reset test test-backend test-frontend test-scripts test-helm test-chart test-deploy-guard test-deploy-eks test-supersede test-pgbouncer e2e dev up down image

setup:
	cd backend && go mod download
	@if [ -f frontend/package.json ]; then \
		if [ -f frontend/package-lock.json ]; then cd frontend && npm ci; else cd frontend && npm install; fi; \
	fi

testdb:
	scripts/testdb.sh start

testdb-stop:
	scripts/testdb.sh stop

testdb-reset:
	scripts/testdb.sh reset

test: test-backend test-frontend

test-backend: testdb
	cd backend && TEST_DATABASE_URL='$(TEST_DATABASE_URL)' go test -race -count=1 ./...

# CI=true keeps Vitest out of watch mode whatever the npm script says.
test-frontend:
	@if [ -f frontend/package.json ]; then cd frontend && CI=true npm test; fi

test-scripts:
	scripts/test-scripts.sh

# Offline chart checks (needs helm): app chart, prod edge-limit guard, Traefik.
test-helm:
	scripts/helm-render-test.sh

# Renders the app chart with helm and checks it (HSTS #277, hosts and route check #250 #289).
test-chart:
	scripts/test-chart.sh

# deploy-eks.sh with stub cloud tools: load-test limits kept out of collab-prod
# by name and by value (#183, #224), no migrate Job logs in CI (#299).
test-deploy-eks:
	scripts/test-deploy-eks.sh

test-deploy-guard:
	scripts/test-deploy-guard.sh

# The deploy workflow's supersede selection, offline with a stub gh (#291).
test-supersede:
	scripts/test-supersede.sh

# The local cluster trusts local connections, so any password works; PgBouncer
# still needs one to check the client.
test-pgbouncer: testdb
	PGBOUNCER_TEST_UPSTREAM_URL="postgres://test:$$(openssl rand -hex 12)@127.0.0.1:$(PGTEST_PORT)/collab?sslmode=disable" \
		scripts/pgbouncer-test.sh all

e2e:
	cd e2e && npm ci && npx playwright install chromium && npm test

dev:
	scripts/dev.sh

up:
	scripts/compose-env.sh
	docker compose up --build

down:
	docker compose down

image:
	docker build -t collab-editor:local .
