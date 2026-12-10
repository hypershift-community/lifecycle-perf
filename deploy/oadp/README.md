# OADP / Velero backups for hypershift-lifecycle-perf

Backs up the `hypershift-lifecycle-perf` namespace — including the `postgres-data`
volume, via file-system (kopia) backup — to an Azure storage container, using the
Red Hat OADP operator on the management cluster.

Nothing in this directory contains credentials: the Azure credentials live in a
`cloud-credentials` secret you create, and `dpa.yaml.tmpl` is rendered from
environment variables.

## 1. Install the OADP operator

```bash
oc apply -k deploy/oadp
oc --namespace openshift-adp wait --for=condition=Available \
  deployment/oadp-operator --timeout=600s
```

`kustomization.yaml` intentionally lists only the operator install. `schedule.yaml`
and the rendered DPA need Velero CRDs, which appear only after the operator is up.

## 2. Create the Azure credentials secret

An Azure service principal (or storage account key) file, as Velero's Azure plugin
expects, stored under the `cloud` key:

```bash
oc create secret generic cloud-credentials \
  --namespace openshift-adp \
  --from-file cloud=./azure-credentials
```

Keep `azure-credentials` out of the repo — `.gitignore` it and delete it once uploaded.

## 3. Render and apply the DataProtectionApplication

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

## 4. Apply the daily schedule

```bash
oc apply -f deploy/oadp/schedule.yaml
oc --namespace openshift-adp get schedule hcp-perf-daily
```

`hcp-perf-daily` runs at 03:00 UTC, backs up the namespace (with the postgres
pre-backup `pg_dump` hook producing `/var/lib/pgsql/data/hcpperf.dump` inside the
volume), and keeps backups for 30 days (`ttl: 720h0m0s`).

## 5. Verify a backup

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

## 6. Verify a restore (into a scratch namespace)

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
