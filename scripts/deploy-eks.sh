#!/usr/bin/env bash
# Deploy one image to the EKS cluster created by infra/environments/prod.
#
#   scripts/deploy-eks.sh <git-sha> [namespace] [values-file]
#
# Steps: kubeconfig -> Traefik (pinned chart) -> runtime Secret from AWS
# Secrets Manager -> helm upgrade --rollback-on-failure of the app -> wait for rollout.
# The image <ecr-repo>:<git-sha> must already be in ECR.
#
# Needs: aws (profile or OIDC credentials), kubectl, helm, jq, terraform
# (for outputs, run from a machine with access to the state bucket).
# No secret value is printed: the Secrets Manager JSON goes straight into
# `kubectl apply` through a pipe.
set -euo pipefail

sha="${1:?usage: deploy-eks.sh <git-sha> [namespace] [values-file]}"
namespace="${2:-collab-prod}"
values="${3:-deploy/helm/collab-editor/values-prod.yaml}"
region="ap-southeast-2"
traefik_chart_version="43.1.0"

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

tf_out() { terraform -chdir=infra/environments/prod output -raw "$1"; }
cluster="$(tf_out eks_cluster_name)"
repo="$(tf_out ecr_repository_url)"
secret_arn="$(tf_out runtime_secret_arn)"

echo "deploy: cluster=$cluster namespace=$namespace image=${repo##*/}:$sha"

aws ecr describe-images --region "$region" --repository-name "${repo##*/}" \
  --image-ids imageTag="$sha" >/dev/null \
  || { echo "image tag $sha is not in ECR" >&2; exit 1; }

aws eks update-kubeconfig --region "$region" --name "$cluster" --alias "$cluster" >/dev/null

helm repo add traefik https://traefik.github.io/charts >/dev/null 2>&1 || true
helm repo update traefik >/dev/null
helm upgrade --install traefik traefik/traefik --version "$traefik_chart_version" \
  --namespace traefik --create-namespace \
  -f deploy/k8s/traefik-values.yaml --rollback-on-failure --wait --timeout 5m

kubectl create namespace "$namespace" --dry-run=client -o yaml | kubectl apply -f - >/dev/null

aws secretsmanager get-secret-value --region "$region" --secret-id "$secret_arn" \
    --query SecretString --output text \
  | jq '{apiVersion: "v1", kind: "Secret", type: "Opaque",
         metadata: {name: "collab-editor-runtime", namespace: "'"$namespace"'"},
         stringData: .}' \
  | kubectl apply -f - >/dev/null
echo "deploy: runtime secret applied"

helm upgrade --install collab-editor deploy/helm/collab-editor \
  --namespace "$namespace" -f "$values" \
  --set image.repository="$repo" --set image.tag="$sha" \
  --rollback-on-failure --wait --timeout 10m

kubectl -n "$namespace" rollout status deployment/collab-editor --timeout 5m
echo "deploy: done ($sha)"
