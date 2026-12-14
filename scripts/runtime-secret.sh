#!/usr/bin/env bash
# Builds the runtime Secret of an app namespace from the runtime JSON
# (Secrets Manager, or SSM for collab-dev) on stdin and prints the Secret
# manifest on stdout, for `kubectl apply -f -` (scripts/deploy-eks.sh).
#
#   scripts/runtime-secret.sh <namespace> <direct|pgbouncer> < runtime.json
#
# DATABASE_URL in the JSON is the direct RDS URL. In the Secret:
#   DATABASE_LISTEN_URL  always the direct URL. For connections that need one
#                        server session for longer than a transaction: LISTEN
#                        (#184), a session-level advisory lock, SET without
#                        LOCAL, a temporary table. PgBouncer itself reads its
#                        upstream from it.
#   DATABASE_URL         the app's pool: the direct URL ("direct"), or the
#                        same user, password and database through the
#                        in-cluster PgBouncer Service in transaction mode
#                        ("pgbouncer", #186): host
#                        pgbouncer.<namespace>.svc.cluster.local:6432,
#                        sslmode=disable (the pod network stays in the VPC;
#                        PgBouncer to RDS is TLS) and
#                        default_query_exec_mode=cache_describe: pgx then
#                        sends unnamed statements, because PgBouncer 1.26.1
#                        closes a client that re-sends the Parse of a named
#                        statement whose first Parse failed, which pgx's
#                        statement cache does (a query on a missing table,
#                        retried on the same connection).
# Every other key is copied as it is.
#
# Nothing here prints a URL or a password: the errors name only the key.
set -euo pipefail

namespace="${1:?usage: runtime-secret.sh <namespace> <direct|pgbouncer>}"
route="${2:?usage: runtime-secret.sh <namespace> <direct|pgbouncer>}"
[[ "$namespace" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$ ]] || { echo "runtime-secret: bad namespace" >&2; exit 1; }
case "$route" in
direct | pgbouncer) ;;
*) echo "runtime-secret: route must be direct or pgbouncer" >&2; exit 1 ;;
esac

jq --arg ns "$namespace" --arg route "$route" '
  def fail(msg): error("runtime-secret: " + msg);
  if type != "object" then fail("the runtime JSON is not an object") else . end
  | if (.DATABASE_URL | type) != "string" then fail("DATABASE_URL is missing") else . end
  # user:password@host[:port]/database[?params]; no "@" or "/" in the
  # password (Terraform url-encodes it).
  | if (.DATABASE_URL | test("^postgres(ql)?://[^:@/]+:[^@/]+@[^@/?]+/[A-Za-z0-9_]+(\\?.*)?$") | not)
    then fail("DATABASE_URL is not postgres://user:password@host/database") else . end
  | .DATABASE_LISTEN_URL = .DATABASE_URL
  | if $route == "pgbouncer" then
      .DATABASE_URL |= (sub("@[^@/?]+/"; "@pgbouncer.\($ns).svc.cluster.local:6432/")
                        | sub("\\?.*$"; "") + "?sslmode=disable&default_query_exec_mode=cache_describe")
    else . end
  | {apiVersion: "v1", kind: "Secret", type: "Opaque",
     metadata: {name: "collab-editor-runtime", namespace: $ns},
     stringData: .}'
