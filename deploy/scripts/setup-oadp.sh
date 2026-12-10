#!/usr/bin/env bash
#
# Install the OADP operator and configure Velero backups of
# hypershift-lifecycle-perf to an Azure storage container, following
# deploy/oadp/README.md.
#
# The kubeconfig must be supplied explicitly so this never accidentally targets
# the wrong cluster. The Azure credentials are read from a file on disk that
# Velero mounts as its "cloud" key: they are never passed on the command line,
# never read from argv, and never printed.
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
OADP_DIR="${REPO_ROOT}/deploy/oadp"

# Namespace the operator, the DPA and the credentials secret all live in.
ADP_NAMESPACE="openshift-adp"
SECRET_NAME="cloud-credentials"
BSL_NAME="dpa-1"

KUBECONFIG_FLAG="${KUBECONFIG:-}"
BACKUP_RG="${AZURE_BACKUP_RG:-}"
STORAGE_ACCOUNT="${AZURE_STORAGE_ACCOUNT:-}"
CONTAINER="${AZURE_BACKUP_CONTAINER:-velero}"
CREDENTIALS_FILE=""
SKIP_SCHEDULE=false

RENDERED_DPA=""

usage() {
  cat <<'EOF'
usage: setup-oadp.sh --credentials-file <path> [flags]

Install the OADP operator on an OpenShift cluster and configure Velero backups
of hypershift-lifecycle-perf to Azure blob storage.

  AZURE_BACKUP_RG=my-rg AZURE_STORAGE_ACCOUNT=myaccount \
    deploy/scripts/setup-oadp.sh --kubeconfig ~/.kube/hcpperf \
    --credentials-file ~/.azure/velero-credentials

The kubeconfig must be supplied explicitly, and the Azure credentials file (the
Azure service-principal or storage-account-key file Velero expects under the
"cloud" key) is only ever read from disk. Export AZURE_* variables to avoid
repeating the storage settings on every run.

flags:
  --kubeconfig <path>       kubeconfig to use (default: $KUBECONFIG)
  --backup-rg <rg>          Azure resource group holding the storage account
                            (default: $AZURE_BACKUP_RG)
  --storage-account <name>  Azure storage account for backups
                            (default: $AZURE_STORAGE_ACCOUNT)
  --credentials-file <path> Azure credentials file for Velero (required;
                            never read from the command line)
  --container <name>        blob container for backups
                            (default: velero, or $AZURE_BACKUP_CONTAINER)
  --skip-schedule           install the operator and DPA only; do not apply
                            the daily backup schedule
  -h, --help                show this help

Run this before relying on backups: it installs the operator, creates
secret/cloud-credentials in openshift-adp, waits for the backup storage
location to report Available, and applies the daily schedule.
EOF
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

warn() {
  printf 'warning: %s\n' "$*" >&2
}

log() {
  printf '==> %s\n' "$*"
}

adp_oc() {
  oc --namespace "$ADP_NAMESPACE" "$@"
}

cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$RENDERED_DPA" && -f "$RENDERED_DPA" ]]; then
    rm -f "$RENDERED_DPA"
  fi
  exit "$status"
}

trap cleanup EXIT
trap 'printf "error: setup-oadp failed (line %s)\n" "$LINENO" >&2' ERR

while (( $# > 0 )); do
  case "$1" in
    --kubeconfig)
      [[ $# -ge 2 && -n "$2" ]] || die "--kubeconfig requires a path"
      KUBECONFIG_FLAG="$2"
      shift 2
      ;;
    --kubeconfig=*)
      KUBECONFIG_FLAG="${1#*=}"
      [[ -n "$KUBECONFIG_FLAG" ]] || die "--kubeconfig requires a path"
      shift
      ;;
    --backup-rg)
      [[ $# -ge 2 && -n "$2" ]] || die "--backup-rg requires a value"
      BACKUP_RG="$2"
      shift 2
      ;;
    --backup-rg=*)
      BACKUP_RG="${1#*=}"
      [[ -n "$BACKUP_RG" ]] || die "--backup-rg requires a value"
      shift
      ;;
    --storage-account)
      [[ $# -ge 2 && -n "$2" ]] || die "--storage-account requires a value"
      STORAGE_ACCOUNT="$2"
      shift 2
      ;;
    --storage-account=*)
      STORAGE_ACCOUNT="${1#*=}"
      [[ -n "$STORAGE_ACCOUNT" ]] || die "--storage-account requires a value"
      shift
      ;;
    --credentials-file)
      [[ $# -ge 2 && -n "$2" ]] || die "--credentials-file requires a path"
      CREDENTIALS_FILE="$2"
      shift 2
      ;;
    --credentials-file=*)
      CREDENTIALS_FILE="${1#*=}"
      [[ -n "$CREDENTIALS_FILE" ]] || die "--credentials-file requires a path"
      shift
      ;;
    --container)
      [[ $# -ge 2 && -n "$2" ]] || die "--container requires a value"
      CONTAINER="$2"
      shift 2
      ;;
    --container=*)
      CONTAINER="${1#*=}"
      [[ -n "$CONTAINER" ]] || die "--container requires a value"
      shift
      ;;
    --skip-schedule)
      SKIP_SCHEDULE=true
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      die "unknown argument: $1"
      ;;
  esac
done

if [[ -n "$KUBECONFIG_FLAG" ]]; then
  [[ -r "$KUBECONFIG_FLAG" ]] || die "kubeconfig is not readable: $KUBECONFIG_FLAG"
  export KUBECONFIG="$KUBECONFIG_FLAG"
else
  usage >&2
  die "no kubeconfig provided; set KUBECONFIG or pass --kubeconfig <path>"
fi

command -v oc >/dev/null 2>&1 || die "oc not found in PATH"

if [[ -z "$BACKUP_RG" ]]; then
  usage >&2
  die "no backup resource group provided; set AZURE_BACKUP_RG or pass --backup-rg <rg>"
fi
if [[ -z "$STORAGE_ACCOUNT" ]]; then
  usage >&2
  die "no storage account provided; set AZURE_STORAGE_ACCOUNT or pass --storage-account <name>"
fi
if [[ -z "$CREDENTIALS_FILE" ]]; then
  usage >&2
  die "no credentials file provided; pass --credentials-file <path>"
fi
[[ -r "$CREDENTIALS_FILE" ]] || die "credentials file is not readable: $CREDENTIALS_FILE"
[[ -s "$CREDENTIALS_FILE" ]] || die "credentials file is empty: $CREDENTIALS_FILE"

# The credentials file holds Azure keys: nudge the operator to tighten a file
# that group or other can read. Mode is queried, contents are never read here.
cred_mode="$(stat -f '%Lp' "$CREDENTIALS_FILE" 2>/dev/null || stat -c '%a' "$CREDENTIALS_FILE" 2>/dev/null || true)"
if [[ -n "$cred_mode" ]]; then
  case "$cred_mode" in
    *00) ;;
    *) warn "credentials file ${CREDENTIALS_FILE} is accessible to group/other (mode ${cred_mode}); consider chmod 600" ;;
  esac
fi

[[ -d "$OADP_DIR" ]] || die "OADP manifests not found: $OADP_DIR"

log "cluster: $(oc config view --minify -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null || echo unknown)"
log "backups: ${STORAGE_ACCOUNT} / container ${CONTAINER} (resource group ${BACKUP_RG})"

log "applying OADP operator manifests from ${OADP_DIR}"
oc apply -k "$OADP_DIR"

wait_until() {
  local timeout="$1" elapsed=0
  shift
  while :; do
    if "$@"; then
      return 0
    fi
    if (( elapsed >= timeout )); then
      return 1
    fi
    sleep 5
    elapsed=$(( elapsed + 5 ))
  done
}

crd_established() {
  oc get crd "$1" -o jsonpath='{.status.conditions[?(@.type=="Established")].status}' 2>/dev/null \
    | grep -q '^True$'
}

bsl_available() {
  adp_oc get backupstoragelocation "$BSL_NAME" -o jsonpath='{.status.phase}' 2>/dev/null \
    | grep -q '^Available$'
}

log "waiting for the operator to install the Velero/OADP CRDs (this can take a few minutes)"
for crd in \
  dataprotectionapplications.oadp.openshift.io \
  backupstoragelocations.velero.io \
  schedules.velero.io; do
  log "waiting for CRD ${crd} to be established (up to 300s)"
  wait_until 300 crd_established "$crd" || {
    printf 'error: timed out after 300s waiting for CRD %s; check the operator install:\n' "$crd" >&2
    printf '  oc --namespace %s get csv\n' "$ADP_NAMESPACE" >&2
    exit 1
  }
done

log "creating/updating secret/${SECRET_NAME} in ${ADP_NAMESPACE} from ${CREDENTIALS_FILE}"
log "(the credentials file is uploaded as the secret's \"cloud\" key and never printed)"
if ! adp_oc create secret generic "$SECRET_NAME" \
  --from-file "cloud=${CREDENTIALS_FILE}" \
  --dry-run=client -o yaml | adp_oc apply -f -; then
  die "failed to create/update secret/${SECRET_NAME}; is ${CREDENTIALS_FILE} valid?"
fi

# render_dpa substitutes the three storage settings into dpa.yaml.tmpl. envsubst
# is used when available (restricted to those names so nothing else in the
# template is touched), otherwise awk does the same substitution.
render_dpa() {
  local tmpl="${OADP_DIR}/dpa.yaml.tmpl"
  [[ -r "$tmpl" ]] || die "template not found: $tmpl"
  if command -v envsubst >/dev/null 2>&1; then
    # shellcheck disable=SC2016
    AZURE_BACKUP_RG="$BACKUP_RG" \
      AZURE_STORAGE_ACCOUNT="$STORAGE_ACCOUNT" \
      AZURE_BACKUP_CONTAINER="$CONTAINER" \
      envsubst '${AZURE_BACKUP_RG} ${AZURE_STORAGE_ACCOUNT} ${AZURE_BACKUP_CONTAINER}' < "$tmpl"
    return 0
  fi
  log "envsubst not found in PATH; rendering ${tmpl} with awk" >&2
  awk -v rg="$BACKUP_RG" -v sa="$STORAGE_ACCOUNT" -v c="$CONTAINER" '
    {
      gsub(/\$\{AZURE_BACKUP_RG\}/, rg)
      gsub(/\$\{AZURE_STORAGE_ACCOUNT\}/, sa)
      gsub(/\$\{AZURE_BACKUP_CONTAINER\}/, c)
      print
    }' "$tmpl"
}

RENDERED_DPA="$(mktemp "${TMPDIR:-/tmp}/hcpperf-dpa.XXXXXX")" || die "mktemp failed"
render_dpa > "$RENDERED_DPA"

if grep -q "\${AZURE_" "$RENDERED_DPA"; then
  die "rendered DataProtectionApplication still has placeholders; check --backup-rg, --storage-account and --container"
fi
if [[ ! -s "$RENDERED_DPA" ]]; then
  die "rendered DataProtectionApplication is empty"
fi

log "applying DataProtectionApplication dpa"
adp_oc apply -f "$RENDERED_DPA"

log "waiting for backupstoragelocation ${BSL_NAME} to become Available (up to 300s)"
if ! wait_until 300 bsl_available; then
  adp_oc describe dpa dpa >&2 || true
  adp_oc get backupstoragelocation "$BSL_NAME" -o yaml >&2 || true
  die "backupstoragelocation ${BSL_NAME} did not report status.phase=Available within 300s"
fi
log "backupstoragelocation ${BSL_NAME} is Available"

if [[ "$SKIP_SCHEDULE" == true ]]; then
  log "skipping the daily backup schedule (--skip-schedule)"
else
  log "applying the daily backup schedule"
  adp_oc apply -f "${OADP_DIR}/schedule.yaml"
fi

log "OADP setup complete"

cat <<'EOF'

Next, verify with a manual test backup:

  oc --namespace openshift-adp create -f - <<'YAML'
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
  oc --namespace openshift-adp get backupstoragelocation dpa-1 -o wide

A good backup reports status.phase=Completed with a non-zero item count. See
deploy/oadp/README.md for restoring that backup into a scratch namespace.
EOF
