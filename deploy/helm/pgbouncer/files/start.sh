#!/bin/sh
# Writes PgBouncer's config from the environment and starts PgBouncer (#186).
#
# PGBOUNCER_UPSTREAM_URL is the direct database URL (DATABASE_LISTEN_URL in
# the runtime Secret): postgres://user:password@host:port/database?params;
# the params are ignored (the TLS mode to the server is
# PGBOUNCER_SERVER_TLS_SSLMODE).
# Its user and password go into the userlist, and its host, port and database
# into [databases]; both files are written to PGBOUNCER_RUN_DIR (an in-memory
# emptyDir in the pod) and readable only by PgBouncer's user. Nothing here
# prints the URL or the password: every error names only the field.
#
# Optional settings (defaults are the production values):
#   PGBOUNCER_PORT                    6432
#   PGBOUNCER_POOL_SIZE               20   server connections of THIS replica
#   PGBOUNCER_MAX_CLIENT_CONN         2000
#   PGBOUNCER_MAX_PREPARED_STATEMENTS 512  pgx's statement cache size
#   PGBOUNCER_SERVER_TLS_SSLMODE      require
#   PGBOUNCER_RUN_DIR                 /run/pgbouncer
set -eu
umask 077

fail() {
	echo "pgbouncer start: $*" >&2
	exit 1
}

# Decodes %XX escapes (urlencode in Terraform); "+" stays a plus.
urldecode() {
	printf '%s' "$1" | awk '
		BEGIN { for (i = 0; i < 256; i++) hex[sprintf("%02x", i)] = sprintf("%c", i) }
		{
			out = ""
			while (match($0, /%[0-9A-Fa-f][0-9A-Fa-f]/)) {
				out = out substr($0, 1, RSTART - 1) hex[tolower(substr($0, RSTART + 1, 2))]
				$0 = substr($0, RSTART + 3)
			}
			printf "%s", out $0
		}'
}

number() { # name value
	case "$2" in
	'' | *[!0-9]*) fail "$1 must be a whole number" ;;
	esac
}

url="${PGBOUNCER_UPSTREAM_URL:-}"
[ -n "$url" ] || fail "PGBOUNCER_UPSTREAM_URL is not set"
case "$url" in
postgres://* | postgresql://*) ;;
*) fail "PGBOUNCER_UPSTREAM_URL must start with postgres://" ;;
esac

rest="${url#*://}"
authority="${rest%%/*}"
[ "$authority" != "$rest" ] || fail "PGBOUNCER_UPSTREAM_URL has no database name"
path="${rest#*/}"
case "$authority" in
*@*) ;;
*) fail "PGBOUNCER_UPSTREAM_URL has no user and password" ;;
esac
userinfo="${authority%@*}"
hostport="${authority##*@}"
case "$userinfo" in
*:*) ;;
*) fail "PGBOUNCER_UPSTREAM_URL has no password" ;;
esac
user="$(urldecode "${userinfo%%:*}")"
password="$(urldecode "${userinfo#*:}")"
database="$(urldecode "${path%%\?*}")"
case "$hostport" in
*:*) host="${hostport%:*}" port="${hostport##*:}" ;;
*) host="$hostport" port=5432 ;;
esac

# The names go into the config files unquoted: allow only what the
# deployment uses (collab, collab_dev, test) so nothing can inject a setting.
for field in user database; do
	eval "value=\$$field"
	case "$value" in
	'' | *[!A-Za-z0-9_]*) fail "the $field in PGBOUNCER_UPSTREAM_URL must be letters, digits or _" ;;
	esac
done
case "$host" in
'' | *[!A-Za-z0-9.-]*) fail "the host in PGBOUNCER_UPSTREAM_URL must be a DNS name or IPv4 address" ;;
esac
number "the port in PGBOUNCER_UPSTREAM_URL" "$port"
[ -n "$password" ] || fail "the password in PGBOUNCER_UPSTREAM_URL is empty"
case "$password" in
*"
"*) fail "the password in PGBOUNCER_UPSTREAM_URL holds a line break" ;;
esac

listen_port="${PGBOUNCER_PORT:-6432}"
pool_size="${PGBOUNCER_POOL_SIZE:-20}"
max_client_conn="${PGBOUNCER_MAX_CLIENT_CONN:-2000}"
max_prepared="${PGBOUNCER_MAX_PREPARED_STATEMENTS:-512}"
server_tls="${PGBOUNCER_SERVER_TLS_SSLMODE:-require}"
run_dir="${PGBOUNCER_RUN_DIR:-/run/pgbouncer}"
number PGBOUNCER_PORT "$listen_port"
number PGBOUNCER_POOL_SIZE "$pool_size"
number PGBOUNCER_MAX_CLIENT_CONN "$max_client_conn"
number PGBOUNCER_MAX_PREPARED_STATEMENTS "$max_prepared"
[ "$pool_size" -ge 1 ] || fail "PGBOUNCER_POOL_SIZE must be at least 1"
case "$server_tls" in
disable | allow | prefer | require | verify-ca | verify-full) ;;
*) fail "PGBOUNCER_SERVER_TLS_SSLMODE is not a PgBouncer sslmode" ;;
esac
mkdir -p "$run_dir"

# userlist.txt: "user" "password", a double quote doubled. A plain-text
# password lets PgBouncer check the app's SCRAM login and log in to the
# server with SCRAM itself.
escaped="$(printf '%s' "$password" | sed 's/"/""/g')"
printf '"%s" "%s"\n' "$user" "$escaped" >"$run_dir/userlist.txt"
unset password escaped userinfo authority rest url PGBOUNCER_UPSTREAM_URL

# pool_size and max_db_connections are per replica: the chart divides the
# server connections of the whole deployment by the replica count.
cat >"$run_dir/pgbouncer.ini" <<INI
[databases]
$database = host=$host port=$port dbname=$database pool_size=$pool_size max_db_connections=$pool_size

[pgbouncer]
listen_addr = 0.0.0.0
listen_port = $listen_port
unix_socket_dir =
pidfile =
logfile =

auth_type = scram-sha-256
auth_file = $run_dir/userlist.txt
; SHOW POOLS / SHOW STATS on the admin database "pgbouncer" for the app user.
stats_users = $user

; Transaction pooling: a server connection is the client's only for one
; transaction. Session state (LISTEN, session advisory locks, SET without
; LOCAL, temporary tables) must use DATABASE_LISTEN_URL, straight to RDS.
pool_mode = transaction
max_client_conn = $max_client_conn
default_pool_size = $pool_size
min_pool_size = 0
reserve_pool_size = 0
max_db_connections = $pool_size
max_user_connections = $pool_size
; Named prepared statements (a client that prepares them) are mapped onto
; whichever server connection runs the transaction (PgBouncer >= 1.21). The
; app's pooled URL sets pgx's default_query_exec_mode=cache_describe, so pgx
; sends unnamed statements: PgBouncer 1.26.1 closes a client that re-sends
; the Parse of a named statement whose first Parse failed (FATAL "prepared
; statement name is already in use"), as pgx's statement cache does.
max_prepared_statements = $max_prepared

; Inside the cluster the app speaks plain TCP to PgBouncer (pod network in
; the VPC's private subnets); PgBouncer to RDS is TLS.
client_tls_sslmode = disable
server_tls_sslmode = $server_tls

server_lifetime = 3600
server_idle_timeout = 600
query_wait_timeout = 120
log_connections = 0
log_disconnections = 0
log_pooler_errors = 1
INI

exec pgbouncer "$run_dir/pgbouncer.ini"
