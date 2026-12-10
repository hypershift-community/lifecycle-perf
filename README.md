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

### 1. Provision a Dedicated ARO HCP Cluster (`deploy/infra/`)

[`deploy/infra/deploy-infra.sh`](deploy/infra/deploy-infra.sh) deploys an ARO HCP cluster, worker node pool, Key Vault, and isolated backup Storage Account via Bicep. See [`deploy/infra/README.md`](deploy/infra/README.md) for parameters, `--what-if` dry runs, and credential retrieval.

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
