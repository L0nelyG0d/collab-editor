# collab-editor developer commands. Run `make setup` once after cloning.
#
#   make setup   install Go and (when frontend/ exists) npm dependencies
#   make testdb  start the throwaway PostgreSQL 16 cluster in .pgtest/ (port 54330)
#   make test    run the backend tests with the race detector against it, then the frontend tests
#   make dev     run the backend on PORT (default 8080) and the Vite dev server
#   make testdb-stop / testdb-reset  stop or wipe the local cluster

SHELL := /bin/bash
TEST_DATABASE_URL ?= postgres://test@localhost:54330/collab?sslmode=disable

.PHONY: setup testdb testdb-stop testdb-reset test test-backend test-frontend dev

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

dev:
	scripts/dev.sh
