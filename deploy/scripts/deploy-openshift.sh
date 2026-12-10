#!/usr/bin/env bash
#
# Deploy (or re-deploy) hypershift-lifecycle-perf onto an OpenShift management
# cluster, e.g. the management cluster hosting an Azure self-managed
# HostedCluster.
#
# The kubeconfig must be supplied explicitly so this never accidentally targets
# the wrong cluster context: set KUBECONFIG or pass --kubeconfig <path>.
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
DEPLOY_DIR="${REPO_ROOT}/deploy/openshift"

# Namespace baked into the manifests; --namespace retargets them when it differs.
MANIFEST_NAMESPACE="$(sed -n 's/^  name: *//p' "${DEPLOY_DIR}/namespace.yaml" | head -n1)"
MANIFEST_NAMESPACE="${MANIFEST_NAMESPACE:-hypershift-lifecycle-perf}"

NAMESPACE="hypershift-lifecycle-perf"
KUBECONFIG_FLAG=""
SKIP_BUILD=false
LOCAL_BUILD=false
BACKFILL=false
WAIT_BACKFILL=false
SUSPEND_CRONJOB=false

usage() {
  cat <<'EOF'
usage: deploy-openshift.sh [flags]

Deploy or re-deploy hypershift-lifecycle-perf on an OpenShift cluster.

The image comes from the public Konflux build:
  quay.io/redhat-user-workloads/crt-redhat-acm-tenant/hypershift-lifecycle-perf:latest
ImageStream/hcp-perf imports it (scheduled, ~every 15 minutes), and
Deployment/hcp-perf-web carries an image.openshift.io/triggers annotation, so
merged main commits roll out without any manual step. The default deploy
imports the tag once immediately so a fresh cluster is current right away.

The kubeconfig must be supplied explicitly so this never targets the wrong
cluster context:

  KUBECONFIG=/path/to/kubeconfig deploy/scripts/deploy-openshift.sh
  deploy/scripts/deploy-openshift.sh --kubeconfig /path/to/kubeconfig
  deploy/scripts/deploy-openshift.sh --local-build --kubeconfig /path/to/kubeconfig

flags:
  --kubeconfig <path>   kubeconfig to use (default: $KUBECONFIG)
  --namespace <ns>      target namespace (default: hypershift-lifecycle-perf)
  --local-build         build hcp-perf:latest in-cluster from this working tree
                        (BuildConfig/hcp-perf, includes uncommitted changes) and
                        restart deployment/hcp-perf-web. For local development
                        only; the next scheduled Quay import replaces it.
  --skip-build          apply manifests only; neither import the Konflux image
                        nor run a local build (reuses the current :latest)
  --backfill            create a uniquely named one-shot scrape job from
                        cronjob/hcp-perf-scraper
  --wait-backfill       wait for the backfill job to complete
                        (implies --backfill)
  --suspend-cronjob     leave cronjob/hcp-perf-scraper suspended after deploy
                        (useful before a pg_restore migration; unsuspend once
                        the restore completes)
  -h, --help            show this help
EOF
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

log() {
  printf '==> %s\n' "$*"
}

trap 'printf "error: deploy failed (line %s)\n" "$LINENO" >&2' ERR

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
    --namespace)
      [[ $# -ge 2 && -n "$2" ]] || die "--namespace requires a value"
      NAMESPACE="$2"
      shift 2
      ;;
    --namespace=*)
      NAMESPACE="${1#*=}"
      [[ -n "$NAMESPACE" ]] || die "--namespace requires a value"
      shift
      ;;
    --skip-build)
      SKIP_BUILD=true
      shift
      ;;
    --local-build)
      LOCAL_BUILD=true
      shift
      ;;
    --backfill)
      BACKFILL=true
      shift
      ;;
    --wait-backfill)
      BACKFILL=true
      WAIT_BACKFILL=true
      shift
      ;;
    --suspend-cronjob)
      SUSPEND_CRONJOB=true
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

if [[ "$SKIP_BUILD" == true && "$LOCAL_BUILD" == true ]]; then
  die "--skip-build and --local-build are mutually exclusive"
fi

if [[ -n "$KUBECONFIG_FLAG" ]]; then
  [[ -r "$KUBECONFIG_FLAG" ]] || die "kubeconfig is not readable: $KUBECONFIG_FLAG"
  export KUBECONFIG="$KUBECONFIG_FLAG"
elif [[ -z "${KUBECONFIG:-}" ]]; then
  usage >&2
  die "no kubeconfig provided; set KUBECONFIG or pass --kubeconfig <path>"
fi

command -v oc >/dev/null 2>&1 || die "oc not found in PATH"

oc_ns() {
  oc --namespace "$NAMESPACE" "$@"
}

# apply_manifest applies a manifest file, retargeting its hardcoded namespace
# when --namespace points somewhere else. oc apply is idempotent either way.
apply_manifest() {
  local file="$1"
  if [[ "$NAMESPACE" == "$MANIFEST_NAMESPACE" ]]; then
    oc apply -f "$file"
    return
  fi
  awk -v old="$MANIFEST_NAMESPACE" -v new="$NAMESPACE" '
    $1 == "namespace:" && $2 == old { print "  namespace: " new; next }
    { print }
  ' "$file" | oc apply -f -
}

SERVER="$(oc config view --minify -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null || true)"
log "target cluster: ${SERVER:-unknown}"
log "target namespace: ${NAMESPACE}"

# set_cronjob_suspend toggles spec.suspend on cronjob/hcp-perf-scraper.
set_cronjob_suspend() {
  oc_ns patch cronjob hcp-perf-scraper --type=merge -p "{\"spec\":{\"suspend\":$1}}"
}

# ensure_postgres_secret creates secret/postgres-credentials with a random
# password when the secret does not exist yet, so a fresh deployment works
# without any credential committed to the repo. The password and DATABASE_URL
# are never printed: oc only reports whether the secret was created.
ensure_postgres_secret() {
  if oc_ns get secret postgres-credentials >/dev/null 2>&1; then
    log "secret/postgres-credentials already exists; leaving it untouched"
    return
  fi

  local user="hcpperf" database="hcpperf" password
  command -v openssl >/dev/null 2>&1 || die "openssl not found in PATH (needed to generate the postgres password)"
  password="$(openssl rand -base64 96 | LC_ALL=C tr -dc 'A-Za-z0-9')"
  password="${password:0:32}"
  [[ ${#password} -eq 32 ]] || die "failed to generate a postgres password (is openssl installed?)"

  log "creating secret/postgres-credentials with a generated password"
  printf 'apiVersion: v1\nkind: Secret\nmetadata:\n  name: postgres-credentials\n  namespace: %s\ntype: Opaque\nstringData:\n  POSTGRESQL_USER: "%s"\n  POSTGRESQL_PASSWORD: "%s"\n  POSTGRESQL_DATABASE: "%s"\n  DATABASE_URL: "postgres://%s:%s@postgres:5432/%s?sslmode=disable"\n' \
    "$NAMESPACE" "$user" "$password" "$database" "$user" "$password" "$database" \
    | oc apply -f -
}

if [[ "$NAMESPACE" == "$MANIFEST_NAMESPACE" ]]; then
  log "applying namespace manifest"
  oc apply -f "${DEPLOY_DIR}/namespace.yaml"
else
  log "creating namespace ${NAMESPACE}"
  oc create namespace "$NAMESPACE" --dry-run=client -o yaml | oc apply -f -
fi

if [[ -f "${DEPLOY_DIR}/networkpolicies.yaml" ]]; then
  log "applying NetworkPolicies"
  apply_manifest "${DEPLOY_DIR}/networkpolicies.yaml"
fi

ensure_postgres_secret

log "applying postgres"
apply_manifest "${DEPLOY_DIR}/postgres.yaml"
oc_ns rollout status deployment/postgres --timeout=300s

log "applying build config"
apply_manifest "${DEPLOY_DIR}/build.yaml"

if [[ "$SKIP_BUILD" == true ]]; then
  log "skipping image refresh (--skip-build): reusing the current hcp-perf:latest"
elif [[ "$LOCAL_BUILD" == true ]]; then
  log "building hcp-perf:latest in-cluster from ${REPO_ROOT} (--local-build; this can take a few minutes)"
  oc_ns start-build hcp-perf --from-dir="${REPO_ROOT}" --follow
else
  log "importing hcp-perf:latest from the Konflux Quay image"
  imported=false
  for attempt in 1 2 3; do
    if oc_ns import-image hcp-perf:latest; then
      imported=true
      break
    fi
    [[ "$attempt" -lt 3 ]] && sleep 3
  done
  [[ "$imported" == true ]] || die "failed to import hcp-perf:latest after 3 attempts"
fi

log "applying web and cronjob"
apply_manifest "${DEPLOY_DIR}/web.yaml"
apply_manifest "${DEPLOY_DIR}/cronjob.yaml"
if [[ "$SUSPEND_CRONJOB" == true ]]; then
  # Patch after the apply: cronjob.yaml carries no suspend field, so this leaves
  # the cronjob suspended until the operator explicitly unsuspends it.
  log "leaving cronjob/hcp-perf-scraper suspended (--suspend-cronjob)"
  set_cronjob_suspend true
fi
if [[ -f "${DEPLOY_DIR}/servicemonitor.yaml" ]] && oc get crd servicemonitors.monitoring.coreos.com >/dev/null 2>&1; then
  log "applying ServiceMonitor"
  apply_manifest "${DEPLOY_DIR}/servicemonitor.yaml"
fi

if [[ "$LOCAL_BUILD" == true ]]; then
  # A Quay import updates the ImageStreamTag and the trigger rolls out on its
  # own; a local build can produce an identical digest-tagged tag, so restart
  # explicitly to guarantee the new build is what serves traffic.
  log "restarting deployment/hcp-perf-web so it picks up the local build"
  oc_ns rollout restart deployment/hcp-perf-web
fi
log "waiting for deployment/hcp-perf-web rollout"
oc_ns rollout status deployment/hcp-perf-web --timeout=300s

ROUTE_HOST="$(oc_ns get route hcp-perf-web -o jsonpath='{.spec.host}')"
[[ -n "$ROUTE_HOST" ]] || die "route hcp-perf-web has no host; is the router settled?"
URL="https://${ROUTE_HOST}"
log "route: ${URL}"

command -v curl >/dev/null 2>&1 || die "curl not found in PATH (needed to check /healthz)"

status=""
for _ in $(seq 1 30); do
  status="$(curl -skS -o /dev/null -w '%{http_code}' --max-time 10 "${URL}/healthz" || true)"
  [[ "$status" == "200" ]] && break
  sleep 2
done
[[ "$status" == "200" ]] || die "health check failed: ${URL}/healthz returned '${status:-no response}'"
log "health check OK: ${URL}/healthz"

if [[ "$SUSPEND_CRONJOB" == true ]]; then
  log "cronjob/hcp-perf-scraper remains suspended; unsuspend when ready with:"
  log "  oc --namespace ${NAMESPACE} patch cronjob hcp-perf-scraper --type=merge -p '{\"spec\":{\"suspend\":false}}'"
fi

if [[ "$BACKFILL" == true ]]; then
  JOB_NAME="hcp-perf-scraper-backfill-$(date -u +%Y%m%d%H%M%S)"
  log "creating one-shot scrape job ${JOB_NAME}"
  oc_ns create job --from=cronjob/hcp-perf-scraper "$JOB_NAME"
  if [[ "$WAIT_BACKFILL" == true ]]; then
    log "waiting for ${JOB_NAME} to complete"
    if ! oc_ns wait --for=condition=complete "job/${JOB_NAME}" --timeout=1800s; then
      oc_ns logs "job/${JOB_NAME}" --tail=50 || true
      die "backfill job ${JOB_NAME} did not complete"
    fi
    log "backfill job ${JOB_NAME} completed"
  else
    log "follow the backfill job with: oc --namespace ${NAMESPACE} logs -f job/${JOB_NAME}"
  fi
fi

log "deploy complete"
printf 'dashboard: %s\n' "$URL"
