# HyperShift Lifecycle Performance Tracker (PoC)

PoC for **CNTRLPLANE-4310**: tracks `HostedCluster` and `NodePool` startup lifecycle timings from HyperShift v2 CI artifacts in GCS, stores them in PostgreSQL, serves an interactive trend/waterfall dashboard, and exports synthesized OpenMetrics (`hypershift_ci_lifecycle_transition_seconds`) aligned with operator Prometheus metrics.

## Monitored Jobs (Initial PoC)
- `pull-ci-openshift-hypershift-main-e2e-v2-aws` (`aws`)
- `pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed` (`azure`)

Each cluster is tagged with its normalized **variant** (`public`, `private`, `etcd-sharded`, `external-oidc`, `autoscaling`, `oauth-lb`, etc.) and the Prow run **result** (`SUCCESS` / `FAILURE`). Dashboard queries and OpenMetrics exports default to `only_success=true` and `exclude_flapped=true`.

## Commands

```bash
go test ./...
go run ./cmd/hcp-perf migrate
go run ./cmd/hcp-perf scrape --max-pages=2 --max-builds=30
go run ./cmd/hcp-perf serve --listen=:8080
```

## Deploying to OpenShift / Azure HostedCluster

`deploy/scripts/deploy-openshift.sh` applies `deploy/openshift/*.yaml`, builds `hcp-perf:latest` from the repo, restarts the web deployment so it picks up the new image, waits for the `postgres` and `hcp-perf-web` rollouts, then prints and health-checks the HTTPS Route. Re-running it is safe and idempotent.

The kubeconfig must be passed explicitly (via `KUBECONFIG` or `--kubeconfig`) so the script never targets the wrong cluster context:

```bash
# Build + deploy (or re-deploy) onto the management cluster hosting the HostedCluster.
KUBECONFIG=~/kubeconfigs/azure-hc deploy/scripts/deploy-openshift.sh

# Manifest-only re-apply; reuse the existing :latest image.
deploy/scripts/deploy-openshift.sh --skip-build --kubeconfig ~/kubeconfigs/azure-hc

# Deploy, then kick off a one-shot scrape backfill and wait for it to finish.
deploy/scripts/deploy-openshift.sh --backfill --wait-backfill --kubeconfig ~/kubeconfigs/azure-hc
```

- `--kubeconfig <path>` kubeconfig to use (default: `$KUBECONFIG`; one of the two is required)
- `--namespace <ns>` target namespace (default: `hypershift-lifecycle-perf`)
- `--skip-build` apply manifests only, do not rebuild `hcp-perf:latest`
- `--backfill` create a uniquely named one-shot job from `cronjob/hcp-perf-scraper`
- `--wait-backfill` wait for that backfill job to complete (implies `--backfill`)

## Keeping Azure Dev HostedCluster Resource Groups Alive

The Azure janitor reaps dev clusters overnight unless their resource groups carry an `openshift_expiryDate` tag. A HostedCluster has **three** resource groups — the main one plus the `-nsg-` (network security group) and `-vnet-` (virtual network) ones — and the tag must be set on **all three**, or the worker VMs disappear mid-run.

Set the tag ~30 days out at creation time and extend it whenever you need more runway:

```bash
EXPIRY_DATE=2027-01-02   # YYYY-MM-DD, e.g. 30 days from today
CLUSTER_NAME=my-hc      # HostedCluster name the RGs are derived from

# At creation, pass it alongside --resource-group-tags:
#   hypershift create cluster azure ... --resource-group-tags openshift_expiryDate=$EXPIRY_DATE

# Extend an existing cluster: tag the main, -nsg-, and -vnet- resource groups.
for rg in $(az group list --query "[?contains(name,'$CLUSTER_NAME')].name" -o tsv); do
  az group update --name "$rg" --set tags.openshift_expiryDate="$EXPIRY_DATE"
  echo "tagged $rg"
done
```

Verify all three groups report the new expiry before walking away:

```bash
az group list --query "[?contains(name,'$CLUSTER_NAME')].{rg:name,expiry:tags.openshift_expiryDate}" -o table
```
