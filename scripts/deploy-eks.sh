#!/usr/bin/env bash
# Deploy one image to the EKS cluster created by infra/environments/prod.
#
#   scripts/deploy-eks.sh <git-sha> [namespace] [values-file ...]
#
# The image <ecr-repo>:<git-sha> must already be in ECR. Several values files
# are layered in order (helm -f), for example values-dev.yaml and then a
# load-test overlay: values-loadtest.yaml raises the login and register limits
# (#183), values-loadtest-edge.yaml the edge limit of Traefik (#187). Both are
# refused for collab-prod before anything touches AWS.
#
# Two callers:
#   - a cluster admin's laptop (AWS profile): also sets up the cluster-scoped
#     parts, i.e. the app namespaces, the CI RBAC and Traefik;
#   - GitHub Actions (one OIDC role per namespace, with rights only there):
#     sets DEPLOY_APP_ONLY=1 and only touches the app namespace.
#
# Inputs come from the environment when set, else from terraform outputs
# (which need access to the state bucket):
#   CLUSTER_NAME, ECR_REPOSITORY_URL, RUNTIME_SECRET_ID
#
# Runtime secret per namespace (#242): only collab-prod gets the production
# secret (RUNTIME_SECRET_ID). collab-dev has its own database, database user
# and JWT secret on the same RDS instance, from an SSM parameter (Terraform
# and scripts/setup-dev-db.sh). Any other namespace, such as one made for a
# load test, must name its own Secrets Manager secret in
# NAMESPACE_RUNTIME_SECRET_ID. Outside collab-prod the DATABASE_URL must use
# the namespace's own database and user (collab-dev -> collab_dev,
# collab-loadtest -> collab_loadtest), checked the way pgx reads the URL, query
# included, so no other namespace reaches prod data; and its JWT_SECRET must
# not be production's, compared by digest with the production secret (#249).
# The Deploy workflow's dev deploy (DEPLOY_APP_ONLY=1) skips that comparison:
# its role cannot read production's secret. All of this happens before
# anything in the cluster changes.
#
# PgBouncer (#186): deploy/helm/pgbouncer/values-<env>.yaml (env = the
# namespace without "collab-"; PGBOUNCER_VALUES overrides the file) decides.
# Off (the default): the app's DATABASE_URL goes straight to RDS and a
# pgbouncer release left from before is removed after the app is rolled out.
# On: the chart is installed first, then DATABASE_URL is pointed at its
# Service (transaction pooling); if the app then fails to roll out, the direct
# URL is put back and the app restarted before the deploy fails (#232).
# Either way DATABASE_LISTEN_URL is the direct RDS URL, for session
# connections (scripts/runtime-secret.sh).
#
# Schema (#295): the chart's pre-install/pre-upgrade hook Job runs
# `server migrate` on direct RDS before the Deployment changes; `helm
# --wait` blocks on it, a failure stops the deploy with the old pods serving
# (--rollback-on-failure). The Job's logs are printed only outside GitHub
# Actions (#299).
#
# No secret value is printed: Secrets Manager JSON goes through pipes and
# shell variables into `kubectl apply`, and what kubectl says when that apply
# fails is never shown, because it quotes the Secret (#315).
set -euo pipefail

sha="${1:?usage: deploy-eks.sh <git-sha> [namespace] [values-file ...]}"
namespace="${2:-collab-prod}"
shift $(( $# < 2 ? $# : 2 ))
values=("$@")
[[ ${#values[@]} -gt 0 ]] || values=(deploy/helm/collab-editor/values-prod.yaml)
region="ap-southeast-2"
traefik_chart_version="43.1.0"
dev_parameter="/collab-editor/dev/runtime"

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

# Before anything touches AWS, raised load-test limits are kept out of
# production twice. By the file: an overlay named values-loadtest*.yaml (the
# app limits of #183, the edge limit of #187) or flagged loadTest: true. By
# the values themselves, which a renamed or unflagged copy cannot dodge: the
# chart is rendered offline with exactly the files and namespace of this
# deploy, and its own checks fail in collab-prod for loadTest: true, for login
# and register limits looser than production's (#224) and for an edge limit
# above production's (templates/_helpers.tpl).
values_args=()
for f in "${values[@]}"; do
  [[ -f "$f" ]] || { echo "values file $f not found" >&2; exit 1; }
  if [[ "$namespace" == "collab-prod" ]] \
    && { [[ "$(basename "$f" | tr '[:upper:]' '[:lower:]')" == values-loadtest*.y*ml ]] \
      || grep -Eiq '^loadTest:[[:space:]]*["'"'"']?(true|yes|on)' "$f"; }; then
    echo "deploy: $f is a load-test overlay (it raises the login and register limits or the edge limit for load tests) and must not be deployed to collab-prod" >&2
    exit 1
  fi
  values_args+=(-f "$f")
done
command -v helm >/dev/null || { echo "deploy: helm is not installed; nothing was deployed" >&2; exit 1; }
helm template collab-editor deploy/helm/collab-editor --namespace "$namespace" \
  "${values_args[@]}" --set image.repository=preflight --set image.tag="$sha" >/dev/null \
  || { echo "deploy: the chart refused these values for $namespace; nothing was deployed" >&2; exit 1; }

[[ "$namespace" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$ ]] \
  || { echo "deploy: $namespace is not a Kubernetes namespace name" >&2; exit 1; }
own_db="${namespace//-/_}"
prod_db="collab"
if [[ "$namespace" != "collab-prod" ]]; then
  [[ "$own_db" != "$prod_db" ]] \
    || { echo "deploy: namespace $namespace would use the production database $prod_db" >&2; exit 1; }
fi
if [[ "$namespace" != "collab-prod" && "$namespace" != "collab-dev" ]]; then
  [[ -n "${NAMESPACE_RUNTIME_SECRET_ID:-}" ]] \
    || { echo "deploy: $namespace needs its own runtime secret: set NAMESPACE_RUNTIME_SECRET_ID to a Secrets Manager secret whose DATABASE_URL is the database $own_db; the production secret is for collab-prod only" >&2; exit 1; }
  if [[ "$NAMESPACE_RUNTIME_SECRET_ID" == "${RUNTIME_SECRET_ID:-}" \
    || "$NAMESPACE_RUNTIME_SECRET_ID" == *collab-editor-prod/runtime* ]]; then
    echo "deploy: NAMESPACE_RUNTIME_SECRET_ID is the production runtime secret; $namespace needs its own" >&2
    exit 1
  fi
fi

tf_out() { terraform -chdir=infra/environments/prod output -raw "$1"; }
cluster="${CLUSTER_NAME:-$(tf_out eks_cluster_name)}"
repo="${ECR_REPOSITORY_URL:-$(tf_out ecr_repository_url)}"

echo "deploy: cluster=$cluster namespace=$namespace image=${repo##*/}:$sha"

aws ecr describe-images --region "$region" --repository-name "${repo##*/}" \
  --image-ids imageTag="$sha" >/dev/null \
  || { echo "image tag $sha is not in ECR" >&2; exit 1; }

# The runtime secret is read and checked before anything in the cluster
# changes (the cluster-scoped parts below included).
if [[ "$namespace" == "collab-prod" ]]; then
  secret_id="${RUNTIME_SECRET_ID:-$(tf_out runtime_secret_arn)}"
  runtime_json="$(aws secretsmanager get-secret-value --region "$region" \
    --secret-id "$secret_id" --query SecretString --output text)"
else
  if [[ "$namespace" == "collab-dev" ]]; then
    runtime_json="$(aws ssm get-parameter --region "$region" --name "$dev_parameter" \
      --with-decryption --query Parameter.Value --output text)"
  else
    runtime_json="$(aws secretsmanager get-secret-value --region "$region" \
      --secret-id "$NAMESPACE_RUNTIME_SECRET_ID" --query SecretString --output text)"
  fi
  # Never let another namespace run on the prod database. The URL is checked
  # the way pgx reads it (#249): pgx applies dbname, database, user, password,
  # host, port, service and options from the query over the path and the user
  # info, so the user and the path must be the namespace's own database and
  # only a fixed list of query keys is allowed (sslmode, connect_timeout,
  # application_name, the pool_* keys of pgxpool), with plain values. Anything
  # this cannot read that way (another scheme, an encoded key, a fragment,
  # several hosts) is refused. Neither the message nor jq's errors show the URL.
  jq -e --arg db "$own_db" '
    .DATABASE_URL as $u
    | ($u | type) == "string"
      and ($u | test("^postgres://" + $db + ":[^@/?#]+@[A-Za-z0-9.-]+(:[0-9]+)?/" + $db + "[?][^#]+$"))
      and ($u | sub("^[^?]*[?]"; "") | split("&")
           | all(test("^(sslmode|connect_timeout|application_name|pool_[a-z_]+)=[A-Za-z0-9_.:-]+$")))' \
    <<<"$runtime_json" >/dev/null 2>&1 \
    || { echo "DATABASE_URL does not point to $own_db; deploy to $namespace stopped. It must be postgres://$own_db:<password>@<host>[:port]/$own_db?<params>, with only sslmode, connect_timeout, application_name and pool_* as params" >&2; exit 1; }
  # Its own JWT_SECRET, never production's (#249): a production JWT_SECRET
  # would make every cookie issued here a valid production session for the
  # user with the same id. Compared by SHA-256 digest; no value is printed or
  # put on a command line.
  jq -e '(.JWT_SECRET | type) == "string" and (.JWT_SECRET | length) > 0' <<<"$runtime_json" >/dev/null 2>&1 \
    || { echo "deploy: the runtime secret of $namespace has no JWT_SECRET; deploy stopped" >&2; exit 1; }
  if [[ "$namespace" == "collab-dev" && "${DEPLOY_APP_ONLY:-0}" == "1" ]]; then
    # The Deploy workflow's dev role may read only the dev parameter, whose
    # JWT_SECRET is Terraform's own random_password.jwt_dev.
    echo "deploy: JWT_SECRET of $namespace not compared with production's (the Deploy workflow's dev role cannot read it)"
  else
    jwt_digest() {
      jq -je '.JWT_SECRET | if type == "string" and length > 0 then . else error("no JWT_SECRET") end' 2>/dev/null \
        | sha256sum | cut -d' ' -f1
    }
    own_jwt_digest="$(jwt_digest <<<"$runtime_json")"
    prod_jwt_digest="$(aws secretsmanager get-secret-value --region "$region" \
      --secret-id "${RUNTIME_SECRET_ID:-$(tf_out runtime_secret_arn)}" --query SecretString --output text \
      | jwt_digest)" \
      || { echo "deploy: could not read production's JWT_SECRET to compare it with $namespace's; nothing was applied" >&2; exit 1; }
    [[ "$own_jwt_digest" != "$prod_jwt_digest" ]] \
      || { echo "deploy: the runtime secret of $namespace has production's JWT_SECRET; give it its own (for example openssl rand -base64 48); nothing was applied" >&2; exit 1; }
    unset own_jwt_digest prod_jwt_digest
  fi
fi

aws eks update-kubeconfig --region "$region" --name "$cluster" --alias "$cluster" >/dev/null

if [[ "${DEPLOY_APP_ONLY:-0}" != "1" ]]; then
  kubectl apply -f deploy/k8s/deployer-rbac.yaml >/dev/null
  helm repo add traefik https://traefik.github.io/charts >/dev/null 2>&1 || true
  helm repo update traefik >/dev/null
  helm upgrade --install traefik traefik/traefik --version "$traefik_chart_version" \
    --namespace traefik --create-namespace \
    -f deploy/k8s/traefik-values.yaml --rollback-on-failure --wait --timeout 5m
fi

pgbouncer_values="${PGBOUNCER_VALUES:-deploy/helm/pgbouncer/values-${namespace#collab-}.yaml}"
route=direct
if [[ -f "$pgbouncer_values" ]]; then
  # Rendered first, not piped into grep -q: with pipefail an early grep exit
  # could fail helm and silently pick "direct".
  pgbouncer_manifest="$(helm template pgbouncer deploy/helm/pgbouncer --namespace "$namespace" -f "$pgbouncer_values")"
  if grep -q '^kind: Deployment$' <<<"$pgbouncer_manifest"; then
    route=pgbouncer
  fi
fi
echo "deploy: database route $route"

# apply_runtime_secret <direct|pgbouncer>: the only place that applies the
# Secret. When the API server refuses a patch, kubectl prints all of it, the
# database password included, on stderr, and the Actions log is public (#315).
# So its stderr is kept out of the output, and only a one-word reason is taken
# from it: the server's (Forbidden, InternalError, ...), or a fixed word for
# the 401 and 422 errors, which kubectl puts in sentences of its own. Returns
# the exit code of the pipeline. runtime-secret.sh names only keys; its own
# errors stay visible.
apply_runtime_secret() {
  local kubectl_stderr line status=0 reason=""
  kubectl_stderr="$(scripts/runtime-secret.sh "$namespace" "$1" <<<"$runtime_json" | kubectl apply -f - 2>&1 >/dev/null)" || status=$?
  [[ "$status" != 0 ]] || return 0
  if [[ "$status" == 127 ]]; then
    reason=": kubectl not found"
  else
    # By line: warnings may come before the error.
    while IFS= read -r line; do
      if [[ "$line" =~ ^Error\ from\ server\ \(([A-Za-z]{1,40})\): ]]; then
        reason=": ${BASH_REMATCH[1]}"
      elif [[ "$line" == *"You must be logged in to the server"* \
        || "$line" == *"the server has asked for the client to provide credentials"* ]]; then
        reason=": Unauthorized"
      elif [[ "$line" == "The request is invalid"* || "$line" =~ ^The\ Secret\ .*\ is\ invalid ]]; then
        reason=": Invalid"
      fi
      [[ -z "$reason" ]] || break
    done <<<"$kubectl_stderr"
  fi
  echo "deploy: could not apply the runtime Secret ($1 route)$reason; kubectl's message is not shown because it can hold the secret values" >&2
  return "$status"
}

# The direct URL in both keys first: PgBouncer reads its upstream from
# DATABASE_LISTEN_URL, and an app pod that restarts before PgBouncer is ready
# still reaches RDS.
apply_runtime_secret direct
echo "deploy: runtime secret applied"

# From the moment the Secret may point at PgBouncer until the app runs on
# it, every way out of the script puts the direct URL back (#244): a failed
# step (set -e), a cancelled run or Ctrl-C (INT, TERM; bash handles them
# once the running command returns), or a failed rollout below. A fallback
# that fails itself says so, since pods that start later would then use the
# pooled route.
pooled_pending=0
direct_secret_failed() {
  echo "deploy: could not put the runtime secret back on direct RDS: DATABASE_URL may still point at PgBouncer; follow _docs/deploy.md \"Roll back to direct RDS\"" >&2
}
on_exit() {
  local status=$?
  if [[ "$pooled_pending" == 1 ]]; then
    pooled_pending=0
    if apply_runtime_secret direct; then
      echo "deploy: stopped (exit $status) before the app ran on PgBouncer; runtime secret back on direct RDS" >&2
    else
      direct_secret_failed
    fi
  fi
  exit "$status"
}
trap on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [[ "$route" == "pgbouncer" ]]; then
  helm upgrade --install pgbouncer deploy/helm/pgbouncer \
    --namespace "$namespace" -f "$pgbouncer_values" \
    --rollback-on-failure --wait --timeout 5m
  kubectl -n "$namespace" rollout status deployment/pgbouncer --timeout 5m
  pooled_pending=1
  apply_runtime_secret pgbouncer
  echo "deploy: runtime secret points DATABASE_URL at PgBouncer"
fi

if ! helm upgrade --install collab-editor deploy/helm/collab-editor \
  --namespace "$namespace" "${values_args[@]}" \
  --set image.repository="$repo" --set image.tag="$sha" \
  --set pgbouncer.enabled="$([[ "$route" == "pgbouncer" ]] && echo true || echo false)" \
  --rollback-on-failure --wait --timeout 10m \
  || ! kubectl -n "$namespace" rollout status deployment/collab-editor --timeout 5m; then
  # A failed migrate hook Job (#295) is kept until the next deploy
  # (hook-succeeded only deletes a good one) and `helm --wait` stopped before
  # the Deployment changed: show why. In GitHub Actions the log is public and
  # the migrate error names the database host and may quote rows (#299), so
  # only the state and the reason are printed there, never `kubectl logs`.
  if kubectl -n "$namespace" get job/collab-editor-migrate >/dev/null 2>&1; then
    echo "deploy: migrate Job failed or did not finish:" >&2
    kubectl -n "$namespace" get job/collab-editor-migrate >&2 || true
    kubectl -n "$namespace" get job/collab-editor-migrate \
      -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}{"\n"}{end}' >&2 || true
    if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
      echo "deploy: read the Job logs with cluster access: kubectl -n $namespace logs job/collab-editor-migrate" >&2
    else
      kubectl -n "$namespace" logs job/collab-editor-migrate --all-containers --tail=100 >&2 || true
    fi
  fi
  # PgBouncer is Ready as soon as it listens, even when it cannot log in to
  # RDS (#232), so a failed app rollout may be the pooled route. Helm has
  # rolled the app back, but the Secret would still send every pod that
  # starts later to PgBouncer: put the direct URL back and restart the app.
  if [[ "$route" == "pgbouncer" ]]; then
    pooled_pending=0
    if ! apply_runtime_secret direct; then
      direct_secret_failed
      exit 1
    fi
    if kubectl -n "$namespace" rollout restart deployment/collab-editor; then
      kubectl -n "$namespace" rollout status deployment/collab-editor --timeout 5m || true
      echo "deploy: app rollout failed; runtime secret back on direct RDS and the app restarted" >&2
    else
      echo "deploy: app rollout failed; runtime secret back on direct RDS, but the app restart failed: run kubectl -n $namespace rollout restart deployment/collab-editor so no pod keeps the pooled URL" >&2
    fi
  fi
  exit 1
fi
pooled_pending=0
unset runtime_json

# Switched off: the app no longer uses PgBouncer, so remove it.
if [[ "$route" == "direct" ]] && helm status pgbouncer --namespace "$namespace" >/dev/null 2>&1; then
  helm uninstall pgbouncer --namespace "$namespace" --wait --timeout 5m
  echo "deploy: pgbouncer removed"
fi
echo "deploy: done ($sha)"
