# HyperShift Lifecycle Performance Tracker (`lifecycle-perf`)

Tracks `HostedCluster` and `NodePool` lifecycle performance from OpenShift HyperShift CI artifacts in GCS (**CNTRLPLANE-4310**). Scrapes presubmit and periodic Prow runs into PostgreSQL, serves an interactive trend/waterfall dashboard across AWS, Azure, GCP, and KubeVirt, and exports synthesized OpenMetrics (`hypershift_ci_lifecycle_transition_seconds`) aligned with operator Prometheus metrics.

## Monitored Streams & Jobs

All monitored jobs live in [`internal/config/config.go`](internal/config/config.go) (`DefaultJobs()`, 25 jobs across 7 dashboard streams):

| Stream | Route | Platforms & Targets |
|---|---|---|
| **Main Presubmits (`main`)** | `/` | AWS (`e2e-v2-aws`), Azure (`e2e-v2-azure-self-managed`), GCP (`e2e-v2-gke`), KubeVirt (`e2e-kubevirt-aws-ovn-reduced`) |
| **OCP 5.2 Periodics** | `/periodics/5.2` | AWS (`e2e-v2-aws`), Azure (`e2e-v2-azure-self-managed`), GCP (`e2e-v2-gke`), KubeVirt (`e2e-kubevirt-aws-ovn-csi`) |
| **OCP 5.1 Periodics** | `/periodics/5.1` | AWS (`e2e-v2-aws`), Azure (`e2e-v2-azure-self-managed`), GCP (`e2e-v2-gke`), KubeVirt (`e2e-kubevirt-aws-ovn-csi`) |
| **OCP 5.0 Periodics** | `/periodics/5.0` | AWS (`e2e-v2-aws`), Azure (`e2e-v2-azure-self-managed`), GCP (`e2e-v2-gke`), KubeVirt (`e2e-kubevirt-aws-ovn-csi`) |
| **OCP 4.22 Periodics** | `/periodics/4.22` | AWS (`e2e-v2-aws`), Azure (`e2e-aks`), KubeVirt (`e2e-kubevirt-aws-ovn-csi`) |
| **OCP 4.21 Periodics** | `/periodics/4.21` | AWS (`e2e-aws-ovn`), Azure (`e2e-aks`), KubeVirt (`e2e-kubevirt-aws-ovn-csi`) |
| **OCP 4.20 Periodics** | `/periodics/4.20` | AWS (`e2e-aws-ovn`), Azure (`e2e-aks`), KubeVirt (`e2e-kubevirt-aws-ovn-csi`) |

Each cluster is tagged with its normalized **variant** (`public`, `private`, `etcd-sharded`, `external-oidc`, `autoscaling`, `oauth-lb`, etc.) and Prow run **result** (`SUCCESS` / `FAILURE`). Dashboard queries and OpenMetrics exports default to `only_success=true` and `exclude_flapped=true`.

## Local Development

```bash
go test ./...
go run ./cmd/hcp-perf migrate
go run ./cmd/hcp-perf scrape --max-pages=2 --max-builds=30
go run ./cmd/hcp-perf serve --listen=:8080
```

## Infrastructure & Deployment

### Deployment Architecture & Tooling

What each layer is actually built and deployed with — and what is deliberately **not** used:

| Layer | Implementation | Not used |
|---|---|---|
| **Azure infrastructure** (ARO HCP cluster, VNet, Key Vault, node pool, backup storage) | **Azure Bicep** in [`deploy/infra/`](deploy/infra/), wired together by [`deploy/infra/deploy-infra.sh`](deploy/infra/deploy-infra.sh) | Terraform |
| **OpenShift app manifests** (namespace, postgres, BuildConfig, web, CronJob, ServiceMonitor) | **Kustomize / plain YAML** in [`deploy/openshift/`](deploy/openshift/), applied by the CLI via [`deploy/scripts/deploy-openshift.sh`](deploy/scripts/deploy-openshift.sh) | Helm, Argo CD or any GitOps controller |
| **Container image build** | In-cluster OpenShift **`BuildConfig`** (`deploy/openshift/build.yaml`, binary Docker build from [`Dockerfile`](Dockerfile)); builder `registry.ci.openshift.org/openshift/release:rhel-9-release-golang-1.25-openshift-5.0`, runtime `registry.access.redhat.com/ubi9/ubi-minimal:latest` | External CI image builds or a prebuilt image pushed to a registry |
| **Database** | PostgreSQL 15 (`quay.io/sclorg/postgresql-15-c9s:latest`) on a **20Gi** PVC (`postgres-data`). The image is publicly pullable from quay.io and needs **no Red Hat Customer Portal pull secret** | A managed Azure database service |
| **DB migration & backups** | `pg_dump -Fc` / `pg_restore` via [`deploy/scripts/migrate-db.sh`](deploy/scripts/migrate-db.sh); **OADP / Velero + Kopia** via [`deploy/oadp/`](deploy/oadp/) and [`deploy/scripts/setup-oadp.sh`](deploy/scripts/setup-oadp.sh) | Logical dumps piped between live clusters as the primary backup mechanism |
| **Entra external auth** (optional) | `deploy/infra/external-auth.bicep` + `deploy/infra/setup-entra-auth.sh` (Microsoft Entra ID external auth, GA API `2026-10-01`) | Bundled identity provider |

### 1. Provision a Dedicated ARO HCP Cluster (`deploy/infra/`)

[`deploy/infra/deploy-infra.sh`](deploy/infra/deploy-infra.sh) deploys an ARO HCP cluster, worker node pool, Key Vault, and isolated backup Storage Account via Bicep. See [`deploy/infra/README.md`](deploy/infra/README.md) for parameters, `--what-if` dry runs, credential retrieval, and the optional Entra ID external auth templates.

```bash
deploy/infra/deploy-infra.sh --what-if
deploy/infra/deploy-infra.sh
```

### 2. Deploy the App to OpenShift (`deploy/openshift/`)

[`deploy/scripts/deploy-openshift.sh`](deploy/scripts/deploy-openshift.sh) applies [`deploy/openshift/`](deploy/openshift/) (Kustomize-ready manifests), creates `secret/postgres-credentials` with a generated password if absent, builds `hcp-perf:latest`, waits for `postgres` and `hcp-perf-web` rollouts, and health-checks the HTTPS Route. Re-running is idempotent.

The kubeconfig must be supplied explicitly (via `KUBECONFIG` or `--kubeconfig`):

```bash
# Full build + deploy
deploy/scripts/deploy-openshift.sh --kubeconfig /path/to/kubeconfig

# Manifest-only re-apply (reuse existing :latest image)
deploy/scripts/deploy-openshift.sh --skip-build --kubeconfig /path/to/kubeconfig

# Fresh deploy before a pg_restore migration (keeps scraper CronJob suspended)
deploy/scripts/deploy-openshift.sh --suspend-cronjob --kubeconfig /path/to/kubeconfig

# Deploy and run a one-shot scrape backfill
deploy/scripts/deploy-openshift.sh --backfill --wait-backfill --kubeconfig /path/to/kubeconfig
```

- `--kubeconfig <path>` kubeconfig to use (default: `$KUBECONFIG`; one of the two is required)
- `--namespace <ns>` target namespace (default: `hypershift-lifecycle-perf`)
- `--skip-build` apply manifests only, do not rebuild `hcp-perf:latest`
- `--suspend-cronjob` leave `cronjob/hcp-perf-scraper` suspended after deploy (useful during a `pg_restore` migration)
- `--backfill` create a uniquely named one-shot job from `cronjob/hcp-perf-scraper`
- `--wait-backfill` wait for that backfill job to complete (implies `--backfill`)

### 3. Automated Backups (`deploy/oadp/`)

[`deploy/oadp/`](deploy/oadp/) installs OpenShift OADP (Velero + Kopia) with a daily schedule targeting `hypershift-lifecycle-perf`. The `postgres` pod carries Velero pre-backup hook annotations that write a consistent `pg_dump -Fc` snapshot into the PV before each backup. See [`deploy/oadp/README.md`](deploy/oadp/README.md) for setup and restore steps.

## Routine Redeploy

Change type decides whether the image has to be rebuilt. Both commands are idempotent and safe to re-run.

```bash
# Go code, templates/UI assets, or Dockerfile changed: rebuild hcp-perf:latest
# inside the cluster, restart hcp-perf-web, and wait for rollout + health check.
deploy/scripts/deploy-openshift.sh --kubeconfig /path/to/kubeconfig

# Manifest-only change (YAML in deploy/openshift/): re-apply manifests only,
# no rebuild; the existing hcp-perf:latest image is reused.
deploy/scripts/deploy-openshift.sh --skip-build --kubeconfig /path/to/kubeconfig
```

`--skip-build` still applies every manifest and still waits for the `postgres` and `hcp-perf-web` rollouts, so a manifest edit is verified the same way as a rebuild.

## Database Migration & Disaster Recovery (Full Rebuild)

### Cluster-to-cluster live DB migration

[`deploy/scripts/migrate-db.sh`](deploy/scripts/migrate-db.sh) copies all seven tables (`prow_runs`, `cluster_timings`, `milestone_timings`, `pod_timings`, `teardown_timings`, `prom_observations`, `prom_histograms`) between clusters with `pg_dump -Fc` / `pg_restore`. Both kubeconfigs are required so the script never dumps from, or restores into, the wrong cluster. Credentials are never read from the command line or printed: `pg_dump`/`pg_restore` run inside the postgres pods and use their own `POSTGRESQL_*` environment.

```bash
# Suspend the scraper on the target first so nothing writes during the restore.
deploy/scripts/deploy-openshift.sh --suspend-cronjob --kubeconfig /path/to/target-kubeconfig

deploy/scripts/migrate-db.sh \
  --source-kubeconfig /path/to/source-kubeconfig \
  --target-kubeconfig /path/to/target-kubeconfig \
  --dump-file /path/to/hcpperf.dump
```

- `--source-kubeconfig` / `--target-kubeconfig` kubeconfigs of the cluster to dump from and restore into (both required)
- `--dump-file <path>` keep the `pg_dump` archive at that path; without it a temporary archive is used and deleted on exit (including on failure)
- `--namespace <ns>` namespace on both clusters (default: `hypershift-lifecycle-perf`), overridable per side with `--source-namespace` / `--target-namespace`
- `--allow-unsuspended` continue even when `cronjob/hcp-perf-scraper` is not suspended (risks concurrent writes and a row-count mismatch)

The script scales `deployment/hcp-perf-web` to zero, terminates leftover database connections, restores with `pg_restore --clean --if-exists --no-owner --no-privileges`, then compares row counts table by table and **fails on any mismatch**. The original web replica count is restored on exit, including on failure, so the dashboard is serving again when the command returns.

### Full rebuild from scratch

Order matters: the cluster has to exist before the app, and the database has to be restored before scraping resumes.

1. `deploy/infra/deploy-infra.sh` — provision the ARO HCP cluster, node pool, Key Vault and backup storage.
2. `az aro hcp cluster request-credential -g <customer-rg> -n <cluster> --admin -f ~/.kube/hcpperf --overwrite-existing` — fetch an admin kubeconfig (credentials are temporary; revoke them when done).
3. `deploy/scripts/deploy-openshift.sh --suspend-cronjob --kubeconfig /path/to/kubeconfig` — fresh install with the scraper left suspended, so it cannot scrape into an empty database while you restore.
4. Restore the data, either way:
   - live cluster-to-cluster: `deploy/scripts/migrate-db.sh --source-kubeconfig /path/to/old-kubeconfig --target-kubeconfig /path/to/kubeconfig`
   - from an OADP/Velero backup: `pg_restore` the `hcpperf.dump` the pre-backup hook wrote into the volume (see [`deploy/oadp/README.md`](deploy/oadp/README.md))
5. Unsuspend the scraper, then verify with a one-shot Job built from the same CronJob:
   ```bash
   oc --namespace hypershift-lifecycle-perf patch cronjob hcp-perf-scraper --type=merge -p '{"spec":{"suspend":false}}'
   deploy/scripts/deploy-openshift.sh --skip-build --backfill --wait-backfill --kubeconfig /path/to/kubeconfig
   ```
6. `deploy/scripts/setup-oadp.sh --kubeconfig /path/to/kubeconfig --backup-rg <backups-rg> --storage-account <storage-account> --credentials-file /path/to/velero-credentials` — re-arm daily backups (optional, required to keep backups flowing after a rebuild).
7. `deploy/infra/setup-entra-auth.sh` — re-apply Entra ID external auth in front of the Console (optional).
