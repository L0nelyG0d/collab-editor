#!/usr/bin/env bash
# Build and serve the production-shaped app against a disposable local database.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if [ -n "${E2E_DATABASE_URL:-}" ]; then
	export DATABASE_URL="$E2E_DATABASE_URL"
else
	export PGTEST_PORT="${PGTEST_PORT:-54341}"
	scripts/testdb.sh start # keeps existing data; the specs use new names
	export DATABASE_URL="postgres://test@localhost:${PGTEST_PORT}/collab?sslmode=disable"
fi

(cd frontend && npm ci && npm run build)
mkdir -p bin
(cd backend && go build -o ../bin/backend .)

export PORT="18765"
export JWT_SECRET="$(openssl rand -hex 32)"
export APP_ENV="development"
export STATIC_DIR="$ROOT/frontend/dist"

exec bin/backend
