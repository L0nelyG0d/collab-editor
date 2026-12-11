#!/usr/bin/env bash
# Deploy one image to the EKS cluster created by infra/environments/prod.
#
#   scripts/deploy-eks.sh <git-sha> [namespace] [values-file]
#
# The image <ecr-repo>:<git-sha> must already be in ECR.
#
# Two callers:
#   - a cluster admin's laptop (AWS profile): also sets up the cluster-scoped
#     parts, i.e. the app namespaces, the CI RBAC and Traefik;
#   - GitHub Actions (OIDC role, rights limited to collab-dev and collab-prod):
#     sets DEPLOY_APP_ONLY=1 and only touches the app namespace.
#
# Inputs come from the environment when set, else from terraform outputs
# (which need access to the state bucket):
#   CLUSTER_NAME, ECR_REPOSITORY_URL, RUNTIME_SECRET_ID
#
# Namespace collab-dev gets its own database (collab_dev on the same RDS
# instance, created on first deploy) and its own JWT secret, so dev data and
# sessions never mix with prod.
#
# No secret value is printed: Secrets Manager JSON goes through pipes and
# shell variables into `kubectl apply`.
set -euo pipefail

sha="${1:?usage: deploy-eks.sh <git-sha> [namespace] [values-file]}"
namespace="${2:-collab-prod}"
values="${3:-deploy/helm/collab-editor/values-prod.yaml}"
region="ap-southeast-2"
traefik_chart_version="43.1.0"
postgres_image="postgres:16-alpine@sha256:a0aa83bb6b608d6d3471e79745b6be0fd25f09d1ae6a2ad87bb4b0074816ffbf"
dev_database="collab_dev"

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

tf_out() { terraform -chdir=infra/environments/prod output -raw "$1"; }
cluster="${CLUSTER_NAME:-$(tf_out eks_cluster_name)}"
repo="${ECR_REPOSITORY_URL:-$(tf_out ecr_repository_url)}"
secret_id="${RUNTIME_SECRET_ID:-$(tf_out runtime_secret_arn)}"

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

runtime_json="$(aws secretsmanager get-secret-value --region "$region" \
  --secret-id "$secret_id" --query SecretString --output text)"

if [[ "$namespace" == "collab-dev" ]]; then
  # Create the dev database once, with the admin URL held only in a
  # short-lived Secret that the init Job reads.
  cleanup_dbinit() {
    kubectl -n "$namespace" delete job collab-editor-dbinit --ignore-not-found --wait=false >/dev/null
    kubectl -n "$namespace" delete secret collab-editor-dbadmin --ignore-not-found >/dev/null
  }
  trap cleanup_dbinit EXIT
  cleanup_dbinit
  jq '{apiVersion: "v1", kind: "Secret", type: "Opaque",
       metadata: {name: "collab-editor-dbadmin", namespace: "'"$namespace"'"},
       stringData: {ADMIN_DATABASE_URL: .DATABASE_URL}}' <<<"$runtime_json" \
    | kubectl apply -f - >/dev/null
  kubectl apply -f - >/dev/null <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: collab-editor-dbinit
  namespace: $namespace
spec:
  backoffLimit: 2
  ttlSecondsAfterFinished: 300
  template:
    spec:
      restartPolicy: Never
      securityContext:
        runAsNonRoot: true
        runAsUser: 70
        seccompProfile: { type: RuntimeDefault }
      containers:
        - name: psql
          image: $postgres_image
          envFrom: [{ secretRef: { name: collab-editor-dbadmin } }]
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: { drop: [ALL] }
          command: ["sh", "-c"]
          args:
            - >-
              psql "\$ADMIN_DATABASE_URL" -tAc "SELECT 1 FROM pg_database WHERE datname = '$dev_database'" | grep -q 1
              || psql "\$ADMIN_DATABASE_URL" -c "CREATE DATABASE $dev_database"
EOF
  kubectl -n "$namespace" wait --for=condition=complete job/collab-editor-dbinit --timeout=3m >/dev/null \
    || { kubectl -n "$namespace" logs job/collab-editor-dbinit >&2 || true; echo "dev database init failed" >&2; exit 1; }
  cleanup_dbinit
  trap - EXIT
  echo "deploy: database $dev_database ready"

  # Keep the dev JWT secret across deploys so dev sessions survive a rollout.
  dev_jwt="$(kubectl -n "$namespace" get secret collab-editor-runtime \
    -o jsonpath='{.data.JWT_SECRET}' 2>/dev/null | base64 -d || true)"
  if [[ -z "$dev_jwt" ]]; then dev_jwt="$(openssl rand -hex 32)"; fi
  # Stop if the rewrite did not match (the URL format changed): dev would
  # otherwise run on the prod database. The message must not hold the URL.
  runtime_json="$(jq --arg jwt "$dev_jwt" --arg db "$dev_database" \
    '.DATABASE_URL |= sub("/collab\\?"; "/" + $db + "?") | .JWT_SECRET = $jwt
     | if (.DATABASE_URL | contains("/" + $db + "?")) then . else error("DATABASE_URL does not point to " + $db + "; dev deploy stopped") end' \
    <<<"$runtime_json")"
  unset dev_jwt
fi

jq '{apiVersion: "v1", kind: "Secret", type: "Opaque",
     metadata: {name: "collab-editor-runtime", namespace: "'"$namespace"'"},
     stringData: .}' <<<"$runtime_json" \
  | kubectl apply -f - >/dev/null
unset runtime_json
echo "deploy: runtime secret applied"

helm upgrade --install collab-editor deploy/helm/collab-editor \
  --namespace "$namespace" -f "$values" \
  --set image.repository="$repo" --set image.tag="$sha" \
  --rollback-on-failure --wait --timeout 10m

kubectl -n "$namespace" rollout status deployment/collab-editor --timeout 5m
echo "deploy: done ($sha)"
