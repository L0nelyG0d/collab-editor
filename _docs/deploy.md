# Deployment

How the app reaches AWS, how to roll back, and what to check when it fails. Rules and approvals are in `rules.md`. Anything here that changes AWS resources needs the user's approval first.

The public endpoint is plain HTTP and **for testing only**: the domain and HTTPS are postponed (#11). Its address is `PROD_URL` in `.github/workflows/deploy.yml`.

## Normal deploy

1. Merge to `main`. After a green CI, the Deploy workflow builds and scans the image, pushes it to ECR under the commit SHA and deploys it to `collab-dev`.
2. A reviewer approves the `production` environment in GitHub. The same image goes to `collab-prod`, followed by a smoke test.
3. Check the running version: `kubectl -n collab-prod get deploy collab-editor -o jsonpath='{.spec.template.spec.containers[0].image}'` ends with the merge commit.

## First setup

Needs the AWS profile `collab`, Terraform, Helm 4, kubectl, jq and Docker.

1. `infra/bootstrap` creates the state bucket and the budget alert. Set `TF_VAR_budget_alert_email`; never commit it.
2. `infra/environments/prod`: run `terraform init -backend-config="bucket=<state bucket>"`, then `terraform plan`, have it approved, then `terraform apply`.
3. In GitHub, set the secrets `AWS_DEPLOY_DEV_ROLE_ARN` and `AWS_DEPLOY_ROLE_ARN` (outputs `github_deploy_dev_role_arn` and `github_deploy_role_arn`) and required reviewers on the `production` environment.
4. Push an image to ECR, then run `AWS_PROFILE=collab scripts/deploy-eks.sh <sha> collab-prod` once as a cluster admin. This also creates the namespaces, the CI permissions and Traefik, which the workflow cannot do.
5. Run `AWS_PROFILE=collab scripts/setup-dev-db.sh` once. It creates the dev database and its user `collab_dev`, which cannot connect to the prod database.

## Roll back

Helm rolls back by itself when a new pod does not become ready. If a bad version is already running:

```sh
aws eks update-kubeconfig --profile collab --region ap-southeast-2 --name collab-editor-prod
helm -n collab-prod history collab-editor
helm -n collab-prod rollback collab-editor <revision> --wait
```

Then revert the commit on `main`, or the next deploy brings the fault back. The schema is not rolled back, so schema changes must stay additive.

## Node autoscaling

Issue #188 (plan #176, section 6). The node group grows from `node_min_size` (1) to `node_max_size` when pods are Pending and shrinks back when nodes are idle. Parts: node group bounds (`infra/environments/prod/main.tf`, `variables.tf`), the managed `vpc-cni` add-on with prefix delegation, the `metrics-server` and `eks-pod-identity-agent` add-ons and the autoscaler's IAM role (`infra/environments/prod/autoscaling.tf`), and the Cluster Autoscaler itself (`deploy/k8s/cluster-autoscaler.yaml`). Every step below is an owner step and changes AWS.

**Cost** (ap-southeast-2 on-demand list prices, read 2026-12-14; check them against the AWS price list before approving). One extra `t3.small` node: EC2 $0.0264/h + public IPv4 $0.005/h (the nodes have public IPs, no NAT) + 20 GiB gp3 about $0.0026/h = **about $0.034/h, about $25/month** if it stays up. The add-ons and the IAM role are free; their pods use node capacity.

| `node_max_size` | Idle | Worst case if left scaled out all month | Example: 4 h load window at the cap |
|---|---|---|---|
| 1 | $0 extra (no autoscaling) | $0 | - |
| **2 (default)** | $0 extra | about +$25/month | about $0.14 |
| 3 | $0 extra | about +$50/month | about $0.27 |
| 4 (50K-100K tiers) | $0 extra | about +$75/month | about $0.41 |
| 6 (validation limit) | $0 extra | about +$125/month | about $0.68 |

A node the autoscaler adds lives at least about 20 minutes (10 minutes before it may be judged unneeded, then 10 minutes unneeded), so each burst costs at least about $0.01. Billing alerts are not caps: only `node_max_size` caps the spend.

**Capacity per `t3.small`.** About 1.9 vCPU and 1.4 GiB allocatable. Requests at idle once #230 (PgBouncer, enabled) and #236 (Traefik x2) are live and this is applied: about 0.95 vCPU and 1.36 GiB on 15 pods (prod app 128Mi, dev app 96Mi, Traefik 2 x 256Mi, PgBouncer 3 x 32Mi, CoreDNS 2 x 70Mi, Alloy 128Mi, metrics-server 200Mi, Cluster Autoscaler 96Mi, plus the aws-node, kube-proxy and pod-identity DaemonSets). That is more than 11 pods, so prefix delegation is needed; it still fits one node, but a rollout surge pod can add a second node for about 20 minutes (cents). If `kubectl -n kube-system get deploy metrics-server` shows 2 replicas, idle needs 2 nodes (+$25/month): say so on #188 before raising the cap. The 100K tier (6 app pods at 500m/384Mi, #189) needs about 3.9 vCPU and 3.5 GiB: 3 nodes at about 85% memory, **4 recommended**.

### Apply (owner)

Profile `collab`, region `ap-southeast-2`, kube context of `collab-editor-prod`. Do the node roll (step 4) in a quiet window: it restarts the single app pod.

1. Check that nothing is installed already by hand: `aws eks list-addons --cluster-name collab-editor-prod`. If `vpc-cni`, `metrics-server` or `eks-pod-identity-agent` is listed, import it first, for example `terraform -chdir=infra/environments/prod import 'aws_eks_addon.vpc_cni' collab-editor-prod:vpc-cni`. Also `kubectl -n kube-system get deploy metrics-server cluster-autoscaler` must answer NotFound for both.
2. `terraform -chdir=infra/environments/prod plan` (add `-var node_max_size=4` only for a load-test window). It must show exactly: **6 to add** (`aws_eks_addon.vpc_cni`, `aws_eks_addon.pod_identity_agent`, `aws_eks_addon.metrics_server`, `aws_iam_role.cluster_autoscaler`, `aws_iam_role_policy.cluster_autoscaler`, `aws_eks_pod_identity_association.cluster_autoscaler`), **1 to change** (`aws_eks_node_group.main`: `scaling_config.max_size` 1 -> 2, in place), **0 to destroy**, plus the two new outputs. If anything says "must be replaced", stop. Post the plan summary on #188, then apply after approval.
3. What the apply does to running pods: the `vpc-cni` add-on takes over the existing `aws-node` DaemonSet (OVERWRITE) and restarts it once; running pods keep their IPs and traffic, new pods wait a few seconds for an IP. The max size change replaces no node. The two new add-ons start 2-3 pods. **No downtime.** Prefix delegation applies to new IPs at once, but the existing node keeps its 11-pod limit until it is replaced.
4. Roll the node so that it comes up with the higher pod limit: `aws eks update-nodegroup-version --cluster-name collab-editor-prod --nodegroup-name primary` and wait with `aws eks wait nodegroup-active --cluster-name collab-editor-prod --nodegroup-name primary`. EKS starts a new node first, then drains the old one (respecting PDBs) and terminates it. **Expected interruption: about 1 minute** while the single app pod (and, before #236, the single Traefik pod) restarts on the new node; open editors reconnect by themselves. If EKS answers that the node group is already at the latest version, roll by hand: `aws eks update-nodegroup-config --cluster-name collab-editor-prod --nodegroup-name primary --scaling-config minSize=1,maxSize=2,desiredSize=2`, wait until `kubectl get nodes` shows the new node Ready, `kubectl drain <old node> --ignore-daemonsets --delete-emptydir-data`, then `aws autoscaling terminate-instance-in-auto-scaling-group --instance-id <old instance> --should-decrement-desired-capacity`.
5. Check the new node: `kubectl describe node | grep -E '^ +(pods|memory|cpu):'`. Capacity `pods` must be above 11 (EKS sets 110 for `t3.small` with prefix delegation) and Allocatable `memory` must still be about 1.4 GiB (about 1,450,000Ki). If Allocatable memory dropped below 1 GiB, EKS reserved memory for 110 pods: roll back (below).
6. `kubectl top nodes` and `kubectl top pods -A` answer (metrics-server).
7. Check the Auto Scaling group tags the IAM policy relies on: `aws autoscaling describe-tags --filters Name=auto-scaling-group,Values=$(terraform -chdir=infra/environments/prod output -raw node_group_asg_name)` must list `eks:cluster-name` = `collab-editor-prod`, `eks:nodegroup-name` = `primary`, `k8s.io/cluster-autoscaler/enabled` and `k8s.io/cluster-autoscaler/collab-editor-prod`.
8. Install the autoscaler: `kubectl apply -f deploy/k8s/cluster-autoscaler.yaml`, then `kubectl -n kube-system logs deploy/cluster-autoscaler | grep -iE 'error|forbidden|AccessDenied'` must print nothing after a minute, and `kubectl -n kube-system get cm cluster-autoscaler-status -o yaml` must show the node group with `maxSize=2` (or the cap you set).
9. Scale test (acceptance criteria of #188): request more CPU than the node has free, then delete it.
   ```sh
   kubectl create namespace ca-test
   kubectl -n ca-test create deployment fill --image=registry.k8s.io/pause:3.10 --replicas=1
   kubectl -n ca-test set resources deployment fill --requests=cpu=1200m,memory=64Mi
   kubectl get nodes -w            # a second node is Ready within about 5 minutes
   kubectl delete namespace ca-test
   kubectl get nodes -w            # the extra node is gone within about 15-20 minutes
   ```
   Record the times on #188. The node count never goes above `node_max_size`: with a cap of 2, a second `fill` pod would stay Pending.
10. IAM scope check: `aws iam simulate-principal-policy --policy-source-arn $(terraform -chdir=infra/environments/prod output -raw cluster_autoscaler_role_arn) --action-names autoscaling:SetDesiredCapacity --resource-arns 'arn:aws:autoscaling:ap-southeast-2:<account>:autoScalingGroup:*:autoScalingGroupName/some-other-asg'` must answer `implicitDeny`.

### Load-test windows

Raise the cap for the window and lower it after: `terraform apply -var node_max_size=4`, run the tiers, then a plain `terraform apply` (back to 2). Terraform leaves the desired size to the autoscaler, so a max size below the current node count is refused by EKS (desired above max) or, if it goes through, removes nodes without a drain. So delete the load first, wait until `kubectl get nodes` shows one node again (about 20 minutes), then lower the cap.

### Roll back

- **Autoscaler only** (nothing else changes): `kubectl delete -f deploy/k8s/cluster-autoscaler.yaml`. The node count then stays where it is; set it with `aws eks update-nodegroup-config --cluster-name collab-editor-prod --nodegroup-name primary --scaling-config minSize=1,maxSize=2,desiredSize=1`.
- **Prefix delegation** (for example Allocatable memory too low in step 5, or `InsufficientCidrBlocks`): `terraform apply -var vpc_cni_prefix_delegation=false`, then roll the node again (step 4). Nodes created after that are back to 11 pods. Do not downgrade the VPC CNI below 1.9.0 while any node still has prefixes.
- **Everything** (#252: this order never deletes `aws-node`):
  1. Delete the autoscaler as above and bring the group to one node (the `update-nodegroup-config` command above; wait until `kubectl get nodes` shows one node).
  2. Turn prefix delegation off and roll the node, as in the bullet above, so that no node uses prefixes any more. After the revert Terraform no longer manages `aws-node`, which keeps the last settings the add-on gave it.
  3. `terraform -chdir=infra/environments/prod state show aws_eks_addon.vpc_cni | grep preserve` must print `preserve = true`. Terraform takes `preserve` from the state when it deletes the add-on; the first apply of #188 stores it. If it prints nothing or `false`, apply this branch's code once more before going on.
  4. Revert the PR on `main` and `terraform plan`: it must show 6 to destroy (the 3 add-ons, the role, its policy, the Pod Identity association), the node group changed in place to max 1, 0 to add. Apply. EKS stops managing `vpc-cni` but leaves `aws-node` running as a self-managed DaemonSet, as before #188; `metrics-server` and the Pod Identity agent are deleted with their pods (`kubectl top` stops working).
  5. Check: `kubectl -n kube-system get ds aws-node` shows it ready on every node, and `aws eks list-addons --cluster-name collab-editor-prod` no longer lists `vpc-cni`.

### Troubleshooting

| Symptom | Look at |
|---|---|
| Pods Pending, no node added | `kubectl -n kube-system logs deploy/cluster-autoscaler`: `AccessDenied` means the Pod Identity association or the ASG tags (step 7); "max size reached" means `node_max_size`; "pod didn't trigger scale-up" lists why (a pod larger than one node never fits) |
| Extra node never removed | `kubectl -n kube-system get cm cluster-autoscaler-status -o yaml`; a pod with a PDB that allows no disruption, or with `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, keeps its node |
| New pods stuck in ContainerCreating with `failed to assign an IP address` | `kubectl -n kube-system logs ds/aws-node -c aws-node`: `InsufficientCidrBlocks` means no free /28 in the public /24 subnets; roll back prefix delegation or add a subnet CIDR reservation |
| `kubectl top` says Metrics API not available | `kubectl -n kube-system get pods -l app.kubernetes.io/name=metrics-server` and `aws eks describe-addon --cluster-name collab-editor-prod --addon-name metrics-server` |
| The app restarted on its own after a deploy | Expected while it has one replica: the autoscaler moved it off a node it removed. #189 (2+ replicas and a PDB) ends this |

## PgBouncer

An in-cluster PgBouncer (`deploy/helm/pgbouncer`, #186) can sit between the app and RDS, so RDS sees a fixed number of connections however many app pods run: 40 for `collab-prod` (2 replicas x 20), 10 for `collab-dev` (1 replica). It is **off by default**; while it is off the only changes in the cluster are that the runtime Secret also holds `DATABASE_LISTEN_URL` (the direct URL) and the app's pod template carries the annotation `collab-editor/database-route: "direct"` (the first deploy rolls the pods anyway, for the new image tag).

How it works:

- One release named `pgbouncer` per app namespace, image `edoburu/pgbouncer` (Docker Hub) pinned by digest in `values.yaml`, scanned with Trivy by the PgBouncer workflow (accepted findings with reasons and an expiry of 2027-03-01, never a CRITICAL: `.github/quality/pgbouncer-trivy.rego`).
- **Transaction pooling.** The app's pool (`DATABASE_URL`) goes through the Service `pgbouncer.<namespace>.svc.cluster.local:6432` in plain TCP (the pod network stays in the VPC's private subnets) with `default_query_exec_mode=cache_describe`. PgBouncer connects to RDS with TLS (`sslmode=require`, like the app did).
- **Session connections stay direct.** `DATABASE_LISTEN_URL` is always the direct RDS URL. Whatever needs one server session (the `LISTEN` connection of #184, a session-level advisory lock, a plain `SET`, a temporary table) must use it, never `DATABASE_URL`. Today's locks are transaction-scoped (`pg_advisory_xact_lock` for the schema, `pg_try_advisory_xact_lock` for the trash purge) and work through PgBouncer. Count one direct connection per app pod on top of the pools.
- **Password.** PgBouncer reads user, password, host and database from `DATABASE_LISTEN_URL` in the namespace's runtime Secret at pod start and writes its userlist into memory (`files/start.sh`). No password is in git, values, the ConfigMap or the logs. After a password change, re-run the deploy, then `kubectl -n <namespace> rollout restart deployment/pgbouncer`.
- **A PgBouncer pod that stops** (a rollout, a node drain, an eviction) lets running transactions finish, but the app keeps its pooled connections to that pod until then, and pgx does not retry: the next query on each of them fails once (`FATAL: server shutting down`, SQLSTATE 08P01), so up to app pods x `DB_MAX_CONNS` requests or sync writes fail per stopped PgBouncer pod (`db.maxConns` is 10 today). New connections go to the other replica within a second. Restart or upgrade PgBouncer at a quiet time; a retry in the app is #234.
- **Budget.** RDS `max_connections` on `db.t4g.micro` is about 80-110 (check: `SHOW max_connections`). 40 + 10 + one `LISTEN` per app pod (up to 10 + 2) + admin stays below it. Change `serverConnections` in `values-<env>.yaml`, a multiple of `replicaCount`.

### Switch it on (owner step)

1. Try dev first: set `enabled: true` in `deploy/helm/pgbouncer/values-dev.yaml` and merge. The Deploy workflow's `scripts/deploy-eks.sh` then applies the runtime Secret with the direct URL, installs PgBouncer and waits for it, points `DATABASE_URL` at it and rolls the app (the pod annotation `collab-editor/database-route` changes to `pgbouncer`). The log line `deploy: database route pgbouncer` confirms it.
2. Check it (commands below): `SHOW POOLS` lists the app's database; the app's `/healthz` is green; the smoke test passes.
3. Practise the rollback once on dev (below), then switch it on again.
4. Do the same with `values-prod.yaml` for `collab-prod`.

### Check it

```sh
ns=collab-prod   # or collab-dev
# Pools and clients. The password comes from the pod's own environment and is never printed.
kubectl -n $ns exec deploy/pgbouncer -- sh -c \
  'a="${PGBOUNCER_UPSTREAM_URL#*://}"; a="${a%%@*}"; PGPASSWORD="${a#*:}" psql -h 127.0.0.1 -p 6432 -U "${a%%:*}" pgbouncer -c "SHOW POOLS" -c "SHOW STATS"'
# Server connections per database on RDS (through PgBouncer, one transaction).
kubectl -n $ns exec deploy/pgbouncer -- sh -c \
  'a="${PGBOUNCER_UPSTREAM_URL#*://}"; d="${a#*/}"; a="${a%%@*}"; PGPASSWORD="${a#*:}" psql -h 127.0.0.1 -p 6432 -U "${a%%:*}" -d "${d%%\?*}" -c "SELECT datname, count(*) FROM pg_stat_activity WHERE datname IS NOT NULL GROUP BY 1"'
```

`sv_active + sv_idle` per pod stays at or below its pool (20 prod, 10 dev); `cl_waiting` above 0 for long means the pool is too small for the load.

### Roll back to direct RDS

- **Automatically, when the switch-on fails:** if the app's rollout fails after `DATABASE_URL` was pointed at PgBouncer (for example PgBouncer listens but cannot log in to RDS: its probes only check the port, #232), `deploy-eks.sh` puts the direct URL back, restarts the app and fails the deploy. PgBouncer stays installed; fix it, then deploy again.
- **With a deploy:** set `enabled: false` in `values-<env>.yaml` and deploy (merge, or re-run the Deploy workflow). `deploy-eks.sh` puts the direct URL back into `DATABASE_URL`, rolls the app, and then uninstalls the `pgbouncer` release.
- **Right now, without a deploy** (PgBouncer is broken): copy the direct URL over the pooled one and restart the app. Nothing is printed:

  ```sh
  kubectl -n $ns get secret collab-editor-runtime -o json \
    | jq '.data.DATABASE_URL = .data.DATABASE_LISTEN_URL
          | del(.metadata.annotations, .metadata.managedFields, .metadata.resourceVersion,
                .metadata.uid, .metadata.creationTimestamp)' \
    | kubectl apply -f - >/dev/null
  kubectl -n $ns rollout restart deployment/collab-editor
  kubectl -n $ns rollout status deployment/collab-editor
  ```

  Then set `enabled: false` in git too, or the next deploy switches PgBouncer back on.

### Local test

`make test-pgbouncer` (or `scripts/pgbouncer-test.sh`) runs the backend suite through the pinned image in transaction mode in front of a local PostgreSQL, checks the chart, the runtime Secret builder, the Trivy policy and `deploy-eks.sh`'s fallback to direct RDS after a failed app rollout (stubbed tools), and checks that `LISTEN` on the direct URL receives a `NOTIFY` sent through PgBouncer. The PgBouncer workflow runs the same in CI with a SCRAM password.

## Troubleshooting

| Symptom | Look at |
|---|---|
| Deploy does not start | CI on `main` must be green; the workflow ignores pull requests |
| `image tag ... is not in ECR` | The build job failed, or the image was removed (ECR keeps the last 20) |
| Trivy fails the build | A fixable HIGH or CRITICAL finding: update the base image or the dependency |
| `DATABASE_URL does not point to collab_dev` | The SSM parameter `/collab-editor/dev/runtime` is wrong; it comes from Terraform. Dev was not deployed |
| Dev only: `password authentication failed` | Run `scripts/setup-dev-db.sh` again; the password in SSM changed |
| Pod runs but is not ready | `/healthz` pings the database: `kubectl -n collab-prod logs deploy/collab-editor`, then the RDS status. With PgBouncer on, also `kubectl -n collab-prod logs deploy/pgbouncer` and `SHOW POOLS` (section PgBouncer) |
| `pgbouncer start: ...` in the PgBouncer log | `DATABASE_LISTEN_URL` is missing from the runtime Secret or malformed; the message names the part, never the value. Re-run the deploy |
| PgBouncer log: `server login failed` | The database password changed: re-run the deploy, then `kubectl rollout restart deployment/pgbouncer` |
| `no more connections allowed (max_client_conn)` or clients waiting | More app pods x `DB_MAX_CONNS` than `maxClientConn`, or a pool too small: `SHOW POOLS`, then `serverConnections` / `maxClientConn` in `deploy/helm/pgbouncer/values*.yaml` |
| `prepared statement ... does not exist` or `... already in use` | The pooled `DATABASE_URL` lost `default_query_exec_mode=cache_describe` (written by `scripts/runtime-secret.sh`) |
| Pod restarts | `kubectl -n collab-prod describe pod`: `OOMKilled` means the memory limit in `values.yaml` |
| 502 or 503 from the address | Traefik (`kubectl -n traefik get pods`), then the ALB target health |
| 429 for normal users | Edge limit: `ingress.rateLimit` in `values.yaml`. Login limits: `backend/ratelimit.go` |
| Log in works but the session is lost | `APP_ENV` is `production` on plain HTTP, so the browser drops the Secure cookie |

Never print the runtime Secret or the Secrets Manager value in a terminal that is shared or logged.
