#!/usr/bin/env bash
# Runs the backend (and the frontend dev server, when frontend/ exists) for
# local development against the collab_dev database of the local cluster
# started by scripts/testdb.sh. Ctrl-C stops everything.
#
# Settings come from the environment, then from a git-ignored .env file at the
# repository root if present. Without JWT_SECRET a random one is generated for
# this run only (sessions do not survive a restart).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if [ -f .env ]; then
	set -a
	# shellcheck disable=SC1091
	. ./.env
	set +a
fi

scripts/testdb.sh start

export PORT="${PORT:-8080}"
export DATABASE_URL="${DATABASE_URL:-postgres://test@localhost:${PGTEST_PORT:-54330}/collab_dev?sslmode=disable}"
export APP_ENV="${APP_ENV:-development}"
# The Vite dev server proxies /api to this backend (frontend/vite.proxy.ts).
export API_PROXY_TARGET="${API_PROXY_TARGET:-http://localhost:$PORT}"
if [ -z "${JWT_SECRET:-}" ]; then
	JWT_SECRET="$(openssl rand -hex 32)"
	export JWT_SECRET
fi

# Build first and run the binary itself, so stopping it needs no signal
# forwarding through `go run`.
mkdir -p bin
(cd backend && go build -o ../bin/backend .)

pids=""
cleanup() {
	trap - INT TERM EXIT
	for pid in $pids; do
		pkill -TERM -P "$pid" 2>/dev/null || true
		kill -TERM "$pid" 2>/dev/null || true
	done
	wait 2>/dev/null || true
}
trap cleanup INT TERM EXIT

bin/backend &
pids="$pids $!"

if [ -f frontend/package.json ]; then
	(cd frontend && exec npm run dev) &
	pids="$pids $!"
fi

# Stop everything as soon as one of the processes exits (portable to bash 3.2,
# which has no `wait -n`).
while :; do
	for pid in $pids; do
		kill -0 "$pid" 2>/dev/null || exit 0
	done
	sleep 1
done
