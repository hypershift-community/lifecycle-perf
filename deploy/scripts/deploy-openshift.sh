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
BACKFILL=false
WAIT_BACKFILL=false

usage() {
  cat <<'EOF'
usage: deploy-openshift.sh [flags]

Deploy or re-deploy hypershift-lifecycle-perf on an OpenShift cluster.

The kubeconfig must be supplied explicitly so this never targets the wrong
cluster context:

  KUBECONFIG=/path/to/kubeconfig deploy/scripts/deploy-openshift.sh --skip-build
  deploy/scripts/deploy-openshift.sh --kubeconfig /path/to/kubeconfig

flags:
  --kubeconfig <path>   kubeconfig to use (default: $KUBECONFIG)
  --namespace <ns>      target namespace (default: hypershift-lifecycle-perf)
  --skip-build          apply manifests only; do not rebuild hcp-perf:latest
  --backfill            create a uniquely named one-shot scrape job from
                        cronjob/hcp-perf-scraper
  --wait-backfill       wait for the backfill job to complete
                        (implies --backfill)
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
    --backfill)
      BACKFILL=true
      shift
      ;;
    --wait-backfill)
      BACKFILL=true
      WAIT_BACKFILL=true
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

if [[ "$NAMESPACE" == "$MANIFEST_NAMESPACE" ]]; then
  log "applying namespace manifest"
  oc apply -f "${DEPLOY_DIR}/namespace.yaml"
else
  log "creating namespace ${NAMESPACE}"
  oc create namespace "$NAMESPACE" --dry-run=client -o yaml | oc apply -f -
fi

log "applying postgres"
apply_manifest "${DEPLOY_DIR}/postgres.yaml"
oc_ns rollout status deployment/postgres --timeout=300s

log "applying build config"
apply_manifest "${DEPLOY_DIR}/build.yaml"

if [[ "$SKIP_BUILD" == false ]]; then
  log "building hcp-perf:latest from ${REPO_ROOT} (this can take a few minutes)"
  oc_ns start-build hcp-perf --from-dir="${REPO_ROOT}" --follow
else
  log "skipping image build (--skip-build)"
fi

log "applying web and cronjob"
apply_manifest "${DEPLOY_DIR}/web.yaml"
apply_manifest "${DEPLOY_DIR}/cronjob.yaml"
if [[ -f "${DEPLOY_DIR}/servicemonitor.yaml" ]] && oc get crd servicemonitors.monitoring.coreos.com >/dev/null 2>&1; then
  log "applying ServiceMonitor"
  apply_manifest "${DEPLOY_DIR}/servicemonitor.yaml"
fi

if [[ "$SKIP_BUILD" == false ]]; then
  log "restarting deployment/hcp-perf-web so it picks up :latest"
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
