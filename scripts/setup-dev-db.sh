#!/usr/bin/env bash
# Create or update the dev database user on the existing RDS instance (#44).
# A cluster admin runs this once after `terraform apply`, and again when the
# dev password changes. CI cannot: it needs the RDS master user.
#
#   AWS_PROFILE=collab scripts/setup-dev-db.sh
#
# RDS is private, so psql runs in a short-lived Job. The Job is in
# collab-prod, because the dev deploy role can read everything in collab-dev.
# No secret value is printed.
set -euo pipefail
cd "$(dirname "$0")/.."

region="ap-southeast-2"
cluster="${CLUSTER_NAME:-collab-editor-prod}"
namespace="collab-prod"
name="collab-editor-dev-db"
image="postgres:16-alpine@sha256:a0aa83bb6b608d6d3471e79745b6be0fd25f09d1ae6a2ad87bb4b0074816ffbf"

# An own kubeconfig, so the admin's current context is neither used nor changed.
KUBECONFIG="$(mktemp)"
export KUBECONFIG
cleanup() {
  kubectl -n "$namespace" delete job,secret,configmap "$name" --ignore-not-found >/dev/null 2>&1 || true
  rm -f "$KUBECONFIG"
}
trap cleanup EXIT
aws eks update-kubeconfig --region "$region" --name "$cluster" >/dev/null

admin_url="$(aws secretsmanager get-secret-value --region "$region" --secret-id "$cluster/runtime" \
  --query SecretString --output text | jq -er .DATABASE_URL)"
dev_password="$(aws ssm get-parameter --region "$region" --name "/collab-editor/dev/runtime" --with-decryption \
  --query Parameter.Value --output text | jq -er '.DATABASE_URL | capture("^postgres://collab_dev:(?<p>[^@]+)@").p')"

kubectl -n "$namespace" delete job,secret,configmap "$name" --ignore-not-found >/dev/null
# Values go through the environment and stdin, never the command line.
ADMIN_URL="$admin_url" DEV_PW="$dev_password" jq -n --arg name "$name" --arg ns "$namespace" \
  '{apiVersion: "v1", kind: "Secret", metadata: {name: $name, namespace: $ns},
    stringData: {ADMIN_DATABASE_URL: env.ADMIN_URL, DEV_DB_PASSWORD: env.DEV_PW}}' | kubectl create -f - >/dev/null
unset admin_url dev_password
kubectl -n "$namespace" create configmap "$name" --from-file=setup.sql=scripts/dev-db-user.sql >/dev/null
kubectl create -f - >/dev/null <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: $name
  namespace: $namespace
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 70
        seccompProfile: { type: RuntimeDefault }
      containers:
        - name: psql
          image: $image
          envFrom: [{ secretRef: { name: $name } }]
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: { drop: [ALL] }
          command: ["sh", "-c", "psql \"\$ADMIN_DATABASE_URL\" -X -q -f /sql/setup.sql"]
          volumeMounts: [{ name: sql, mountPath: /sql }]
      volumes:
        - name: sql
          configMap: { name: $name }
EOF
if ! kubectl -n "$namespace" wait --for=condition=complete "job/$name" --timeout=2m >/dev/null; then
  kubectl -n "$namespace" logs "job/$name" >&2 || true
  echo "dev database setup failed" >&2
  exit 1
fi
echo "dev database user ready"
