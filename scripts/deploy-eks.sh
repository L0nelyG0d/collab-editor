#!/usr/bin/env bash
# Deploy one image to the EKS cluster created by infra/environments/prod.
#
#   scripts/deploy-eks.sh <git-sha> [namespace] [values-file ...]
#
# The image <ecr-repo>:<git-sha> must already be in ECR. Several values files
# are layered in order (helm -f), for example values-dev.yaml and then the
# load-test overlay values-loadtest.yaml. The load-test overlay raises the
# login and register limits (#183) and is refused for collab-prod.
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
# Namespace collab-dev has its own database, database user and JWT secret on
# the same RDS instance, from an SSM parameter (Terraform and
# scripts/setup-dev-db.sh), so dev cannot reach prod data.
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

# Before anything touches AWS: raised load-test limits never reach production,
# whether the overlay is named values-loadtest*.yaml or sets loadTest: true.
values_args=()
for f in "${values[@]}"; do
  [[ -f "$f" ]] || { echo "values file $f not found" >&2; exit 1; }
  if [[ "$namespace" == "collab-prod" ]] \
    && { [[ "$(basename "$f")" == values-loadtest*.yaml ]] || grep -Eq '^loadTest:[[:space:]]*true' "$f"; }; then
    echo "deploy: $f raises the login and register limits for load tests and must not be deployed to collab-prod" >&2
    exit 1
  fi
  values_args+=(-f "$f")
done
# By value too (#224): a renamed or unflagged copy of the overlay cannot dodge
# the chart's own checks, which fail in collab-prod for loadTest: true and for
# login and register limits looser than production's (templates/_helpers.tpl).
# Rendered offline with exactly the files and namespace of this deploy.
command -v helm >/dev/null || { echo "deploy: helm is not installed; nothing was deployed" >&2; exit 1; }
helm template collab-editor deploy/helm/collab-editor --namespace "$namespace" \
  "${values_args[@]}" --set image.repository=preflight --set image.tag="$sha" >/dev/null \
  || { echo "deploy: the chart refused these values for $namespace; nothing was deployed" >&2; exit 1; }

tf_out() { terraform -chdir=infra/environments/prod output -raw "$1"; }
cluster="${CLUSTER_NAME:-$(tf_out eks_cluster_name)}"
repo="${ECR_REPOSITORY_URL:-$(tf_out ecr_repository_url)}"

echo "deploy: cluster=$cluster namespace=$namespace image=${repo##*/}:$sha"

aws ecr describe-images --region "$region" --repository-name "${repo##*/}" \
  --image-ids imageTag="$sha" >/dev/null \
  || { echo "image tag $sha is not in ECR" >&2; exit 1; }

aws eks update-kubeconfig --region "$region" --name "$cluster" --alias "$cluster" >/dev/null

if [[ "${DEPLOY_APP_ONLY:-0}" != "1" ]]; then
  kubectl apply -f deploy/k8s/deployer-rbac.yaml >/dev/null
  helm repo add traefik https://traefik.github.io/charts >/dev/null 2>&1 || true
  helm repo update traefik >/dev/null
  helm upgrade --install traefik traefik/traefik --version "$traefik_chart_version" \
    --namespace traefik --create-namespace \
    -f deploy/k8s/traefik-values.yaml --rollback-on-failure --wait --timeout 5m
fi

if [[ "$namespace" == "collab-dev" ]]; then
  runtime_json="$(aws ssm get-parameter --region "$region" --name "$dev_parameter" \
    --with-decryption --query Parameter.Value --output text)"
  # Never let dev run on the prod database. The message must not hold the URL;
  # jq's own error would quote the start of a value that is not a string.
  jq -e '.DATABASE_URL | test("^postgres://collab_dev:[^@]+@[^/]+/collab_dev\\?")' <<<"$runtime_json" >/dev/null 2>&1 \
    || { echo "DATABASE_URL does not point to collab_dev; dev deploy stopped" >&2; exit 1; }
else
  secret_id="${RUNTIME_SECRET_ID:-$(tf_out runtime_secret_arn)}"
  runtime_json="$(aws secretsmanager get-secret-value --region "$region" \
    --secret-id "$secret_id" --query SecretString --output text)"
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
