#!/usr/bin/env bash
# Throwaway local PostgreSQL 16 cluster for tests and local development.
#
# The cluster lives in the git-ignored .pgtest/ directory at the repository
# root and listens on localhost only. It has two databases:
#   collab      used by the test suite (TEST_DATABASE_URL)
#   collab_dev  used by `make dev` (DATABASE_URL)
# The role "test" has no password and the cluster trusts local connections, so
# nothing secret is involved. It never touches any other PostgreSQL server.
# It listens on TCP only: a Unix socket inside a deep checkout would pass the
# 103-byte socket path limit of macOS.
#
# Usage: scripts/testdb.sh start|stop|status|reset|url
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIR="$ROOT/.pgtest"
DATA="$DIR/data"
PORT="${PGTEST_PORT:-54330}"
PGUSER_NAME="test"
DATABASES=(collab collab_dev)

# Prefer PostgreSQL 16 from Homebrew; fall back to whatever is on PATH.
for d in "${PG_BIN:-}" /opt/homebrew/opt/postgresql@16/bin /usr/local/opt/postgresql@16/bin /usr/lib/postgresql/16/bin; do
	if [ -n "$d" ] && [ -x "$d/pg_ctl" ]; then
		PATH="$d:$PATH"
		break
	fi
done
for tool in initdb pg_ctl psql pg_isready; do
	command -v "$tool" >/dev/null || { echo "testdb: $tool not found; install PostgreSQL 16 or set PG_BIN" >&2; exit 1; }
done

export LC_ALL="${LC_ALL:-en_US.UTF-8}"

running() { pg_ctl -D "$DATA" status >/dev/null 2>&1; }

psql_q() { psql -h localhost -p "$PORT" -U "$PGUSER_NAME" -d postgres -v ON_ERROR_STOP=1 -tAq "$@"; }

start() {
	mkdir -p "$DIR"
	if [ ! -f "$DATA/PG_VERSION" ]; then
		echo "testdb: initialising cluster in $DATA"
		initdb -D "$DATA" -U "$PGUSER_NAME" --auth=trust --encoding=UTF8 >"$DIR/initdb.log"
	fi
	if ! running; then
		echo "testdb: starting on port $PORT"
		pg_ctl -D "$DATA" -l "$DIR/server.log" -w \
			-o "-p $PORT -c unix_socket_directories='' -c listen_addresses=localhost -c fsync=off -c synchronous_commit=off -c full_page_writes=off" \
			start >/dev/null
	fi
	for _ in $(seq 1 50); do
		pg_isready -h localhost -p "$PORT" -q && break
		sleep 0.1
	done
	for db in "${DATABASES[@]}"; do
		if [ "$(psql_q -c "SELECT 1 FROM pg_database WHERE datname = '$db'")" != "1" ]; then
			psql_q -c "CREATE DATABASE $db"
		fi
	done
	echo "testdb: ready ($(url))"
}

stop() {
	if running; then
		pg_ctl -D "$DATA" -m fast -w stop >/dev/null
		echo "testdb: stopped"
	fi
}

url() { echo "postgres://$PGUSER_NAME@localhost:$PORT/collab?sslmode=disable"; }

case "${1:-start}" in
start) start ;;
stop) stop ;;
status) if running; then echo "testdb: running on port $PORT"; else echo "testdb: stopped"; exit 1; fi ;;
reset)
	stop
	rm -rf "$DIR"
	start
	;;
url) url ;;
*)
	echo "usage: $0 start|stop|status|reset|url" >&2
	exit 2
	;;
esac
