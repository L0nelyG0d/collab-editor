#!/usr/bin/env bash
# Creates the git-ignored .env for docker compose with random secrets, once.
# An existing .env is left alone; missing keys are appended.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
ENV_FILE="${ENV_FILE:-$ROOT/.env}"

touch "$ENV_FILE"
chmod 600 "$ENV_FILE"
add() {
	grep -q "^$1=" "$ENV_FILE" || echo "$1=$2" >>"$ENV_FILE"
}
add POSTGRES_PASSWORD "$(openssl rand -hex 24)"
add JWT_SECRET "$(openssl rand -hex 32)"
echo "compose-env: $ENV_FILE has POSTGRES_PASSWORD and JWT_SECRET"
