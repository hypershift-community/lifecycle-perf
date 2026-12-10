# OADP / Velero backups for hypershift-lifecycle-perf

Backs up the `hypershift-lifecycle-perf` namespace — including the `postgres-data`
volume, via file-system (kopia) backup — to an Azure storage container, using the
Red Hat OADP operator on the management cluster.

Nothing in this directory contains credentials: the Azure credentials live in a
`cloud-credentials` secret you create, and `dpa.yaml.tmpl` is rendered from
environment variables.

## Prerequisites (ARO HCP Pull Secret)

The `redhat-oadp-operator` Subscription pulls its operator images from
`registry.redhat.io`, which requires Red Hat registry credentials. On ARO HCP
clusters `openshift-config/pull-secret` is managed by HyperShift, so editing it
directly is not an option - the platform will reconcile your change away.

Configure the Red Hat registry credentials through `kube-system/global-pull-secret`
instead. The `global-pull-secret-syncer` component copies that secret into the
pull secrets of the workload namespaces (including `openshift-adp`), so the
operator can pull once it is in place:

```bash
# Copy your global pull secret to a cluster-wide location you can edit.
oc get secret/pull-secret -n openshift-config \
  -o jsonpath='{.data.\.dockerconfigjson}' \
  | base64 -d > /tmp/dockerconfig.json

# Add the auth.redhat.com / registry.redhat.io entry, then publish it cluster-wide.
oc create secret generic global-pull-secret -n kube-system \
  --from-file=.dockerconfigjson=/tmp/dockerconfig.json \
  --type=kubernetes.io/dockerconfigjson
```

Confirm the operator can pull before continuing:

```bash
oc --namespace openshift-adp get pods
oc --namespace openshift-adp get events --field-selector reason=Failed --sort-by=.lastTimestamp | tail
```

## Automated setup (recommended)

[`deploy/scripts/setup-oadp.sh`](../scripts/setup-oadp.sh) does everything in
the manual reference below in one idempotent run: installs the operator and
waits for it, creates `secret/cloud-credentials` in `openshift-adp` from a
credentials file on disk, renders and applies the DataProtectionApplication,
waits for `backupstoragelocation/dpa-1` to report `Available`, and applies the
daily schedule.

```bash
export AZURE_BACKUP_RG=<backups-rg>
export AZURE_STORAGE_ACCOUNT=<storage-account>

deploy/scripts/setup-oadp.sh --kubeconfig /path/to/kubeconfig \
  --credentials-file /path/to/velero-credentials
```

- `--kubeconfig <path>` kubeconfig to use (default: `$KUBECONFIG`; one of the two is required)
- `--backup-rg <rg>` Azure resource group holding the storage account (default: `$AZURE_BACKUP_RG`)
- `--storage-account <name>` Azure storage account for backups (default: `$AZURE_STORAGE_ACCOUNT`)
- `--credentials-file <path>` Azure credentials file for Velero (required; read from disk only, never from the command line)
- `--container <name>` blob container for backups (default: `velero`, or `$AZURE_BACKUP_CONTAINER`)
- `--skip-schedule` install the operator and DPA only; do not apply the daily backup schedule

`deploy-infra.sh` prints the generated storage account name at the end of its
run; see [`deploy/infra/README.md`](../infra/README.md) for how it is derived.

## Manual reference

The steps below are the manual equivalent of `setup-oadp.sh`; they stay here so
a failed run can be picked apart one step at a time.

### 1. Install the OADP operator

```bash
oc apply -k deploy/oadp
oc --namespace openshift-adp wait --for=condition=Available \
  deployment/oadp-operator --timeout=600s
```

`kustomization.yaml` intentionally lists only the operator install. `schedule.yaml`
and the rendered DPA need Velero CRDs, which appear only after the operator is up.

### 2. Create the Azure credentials secret

An Azure service principal (or storage account key) file, as Velero's Azure plugin
expects, stored under the `cloud` key:

```bash
oc create secret generic cloud-credentials \
  --namespace openshift-adp \
  --from-file cloud=./azure-credentials
```

Keep `azure-credentials` out of the repo — `.gitignore` it and delete it once uploaded.

### 3. Render and apply the DataProtectionApplication

```bash
export AZURE_BACKUP_RG=<resource-group>
export AZURE_STORAGE_ACCOUNT=<storage-account>
export AZURE_BACKUP_CONTAINER=${AZURE_BACKUP_CONTAINER:-velero}

envsubst < deploy/oadp/dpa.yaml.tmpl | oc apply -f -

oc --namespace openshift-adp wait --for=condition=Reconciled \
  dpa/dpa --timeout=600s
oc --namespace openshift-adp get backupstoragelocation
```

The backup storage location is `dpa-1`; `schedule.yaml` names it explicitly.

### 4. Apply the daily schedule

```bash
oc apply -f deploy/oadp/schedule.yaml
oc --namespace openshift-adp get schedule hcp-perf-daily
```

`hcp-perf-daily` runs at 03:00 UTC, backs up the namespace (with the postgres
pre-backup `pg_dump` hook producing `/var/lib/pgsql/data/hcpperf.dump` inside the
volume), and keeps backups for 30 days (`ttl: 720h0m0s`).

### 5. Verify a backup

```bash
# On-demand backup of the same scope.
oc create -f - <<'YAML'
apiVersion: velero.io/v1
kind: Backup
metadata:
  name: hcp-perf-manual
  namespace: openshift-adp
spec:
  includedNamespaces:
    - hypershift-lifecycle-perf
  defaultVolumesToFsBackup: true
  storageLocation: dpa-1
  ttl: 720h0m0s
YAML

oc --namespace openshift-adp wait --for=condition=Complete backup/hcp-perf-manual --timeout=1800s
oc --namespace openshift-adp get backup hcp-perf-manual -o yaml
oc --namespace hypershift-lifecycle-perf get pod -l app=postgres \
  -o jsonpath='{.items[0].spec.containers[0].name}{"\n"}'
# the dump written by the pre-backup hook:
oc --namespace hypershift-lifecycle-perf exec deploy/postgres -- ls -l /var/lib/pgsql/data/hcpperf.dump
```

Backup phase must be `Completed` and the item count non-zero.

### 6. Verify a restore (into a scratch namespace)

```bash
oc create namespace hcpperf-restore-test
oc create -f - <<'YAML'
apiVersion: velero.io/v1
kind: Restore
metadata:
  name: hcp-perf-manual-restore
  namespace: openshift-adp
spec:
  backupName: hcp-perf-manual
  includedNamespaces:
    - hypershift-lifecycle-perf
  namespaceMapping:
    hypershift-lifecycle-perf: hcpperf-restore-test
YAML

oc --namespace openshift-adp wait --for=condition=Complete restore/hcp-perf-manual-restore --timeout=1800s
oc --namespace openshift-adp get restore hcp-perf-manual-restore -o yaml
```

Do not restore over the live namespace: stop the web Deployment and the scraper
CronJob first (`deploy-openshift.sh --suspend-cronjob`), or verify in the scratch
namespace as above and then migrate the data with `pg_restore`.
