#!/usr/bin/env bash
#
# Enable OpenShift user-workload monitoring for hypershift-lifecycle-perf and
# route its alerts to Slack (#team-ocp-hypershift-alerts), following
# deploy/monitoring/README.md.
#
# The Slack Incoming Webhook URL is a credential. It is read from a file on disk
# (--webhook-url-file) or typed at a hidden prompt, handed straight to
# secret/slack-alertmanager-webhook, and never passed via argv, echoed or
# printed -- not even inside error messages.
#
# The kubeconfig must be supplied explicitly so this never accidentally targets
# the wrong cluster: set KUBECONFIG or pass --kubeconfig <path>.
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
MONITORING_DIR="${REPO_ROOT}/deploy/monitoring"
SERVICEMONITOR_FILE="${REPO_ROOT}/deploy/openshift/servicemonitor.yaml"
CLUSTER_MONITORING_FILE="${MONITORING_DIR}/cluster-monitoring-config.yaml"
PROMETHEUSRULE_FILE="${MONITORING_DIR}/prometheusrule.yaml"
ALERTMANAGERCONFIG_FILE="${MONITORING_DIR}/alertmanagerconfig.yaml"

# Namespace baked into the manifests; --namespace retargets them when it differs.
MANIFEST_NAMESPACE="$(sed -n 's/^  name: *//p' "${REPO_ROOT}/deploy/openshift/namespace.yaml" | head -n1)"
MANIFEST_NAMESPACE="${MANIFEST_NAMESPACE:-hypershift-lifecycle-perf}"

NAMESPACE="hypershift-lifecycle-perf"
KUBECONFIG_FLAG="${KUBECONFIG:-}"
WEBHOOK_FILE=""
SKIP_CLUSTER_CONFIG=false
SKIP_SECRET=false
DRY_RUN=false

SECRET_NAME="slack-alertmanager-webhook"
CLUSTER_MONITORING_NAMESPACE="openshift-monitoring"
CLUSTER_MONITORING_CONFIG="cluster-monitoring-config"
UWM_NAMESPACE="openshift-user-workload-monitoring"
# Anything that does not start with this is rejected before it can be stored.
# The value itself is never echoed, here or in any error message.
WEBHOOK_PREFIX="https://hooks.slack.com/services/"

usage() {
  cat <<'EOF'
usage: setup-alerting.sh [flags]

Enable user-workload monitoring on an OpenShift cluster and route
hypershift-lifecycle-perf alerts to Slack #team-ocp-hypershift-alerts.

  deploy/scripts/setup-alerting.sh --kubeconfig ~/.kube/hcpperf \
    --webhook-url-file ~/.config/hcpperf/slack-webhook

The script is idempotent. In order it creates or merges
openshift-monitoring/cluster-monitoring-config (enableUserWorkload), stores the
Slack webhook in secret/slack-alertmanager-webhook, applies the ServiceMonitor,
PrometheusRule and AlertmanagerConfig, then waits for the user-workload
Prometheus and Thanos Ruler to become Ready.

The webhook URL is only ever read from disk or a hidden prompt: it is never
passed on the command line and never printed.

If no --webhook-url-file or --skip-secret is given and the secret does not
exist yet, the script prompts for the URL with a hidden read. In a
non-interactive shell it fails instead of hanging.

flags:
  --kubeconfig <path>       kubeconfig to use (default: $KUBECONFIG; required
                            unless --dry-run)
  --namespace <ns>          target namespace (default: hypershift-lifecycle-perf)
  --webhook-url-file <path> file holding the Slack Incoming Webhook URL
                            (trailing newline stripped; contents never printed)
  --skip-cluster-config     do not touch
                            openshift-monitoring/cluster-monitoring-config
                            (already managed elsewhere, e.g. GitOps)
  --skip-secret             reuse an existing
                            secret/slack-alertmanager-webhook without modifying it
  --dry-run                 validate the manifests and print the planned actions
                            without contacting the cluster
  -h, --help                show this help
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

trap 'printf "error: setup-alerting failed (line %s)\n" "$LINENO" >&2' ERR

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
    --webhook-url-file)
      [[ $# -ge 2 && -n "$2" ]] || die "--webhook-url-file requires a path"
      WEBHOOK_FILE="$2"
      shift 2
      ;;
    --webhook-url-file=*)
      WEBHOOK_FILE="${1#*=}"
      [[ -n "$WEBHOOK_FILE" ]] || die "--webhook-url-file requires a path"
      shift
      ;;
    --skip-cluster-config)
      SKIP_CLUSTER_CONFIG=true
      shift
      ;;
    --skip-secret)
      SKIP_SECRET=true
      shift
      ;;
    --dry-run)
      DRY_RUN=true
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

if [[ "$DRY_RUN" == false ]]; then
  if [[ -z "$KUBECONFIG_FLAG" ]]; then
    usage >&2
    die "no kubeconfig provided; set KUBECONFIG or pass --kubeconfig <path> (--dry-run needs none)"
  fi
  [[ -r "$KUBECONFIG_FLAG" ]] || die "kubeconfig is not readable: $KUBECONFIG_FLAG"
  export KUBECONFIG="$KUBECONFIG_FLAG"
  command -v oc >/dev/null 2>&1 || die "oc not found in PATH"
fi

# validate_yaml parses every document in a manifest with whichever YAML parser
# the workstation has. It never writes anything.
validate_yaml() {
  local file="$1"
  if command -v python3 >/dev/null 2>&1; then
    python3 -c '
import sys

import yaml

for path in sys.argv[1:]:
    with open(path) as fh:
        list(yaml.safe_load_all(fh))
' "$file"
    return 0
  fi
  if command -v ruby >/dev/null 2>&1; then
    ruby -ryaml -e 'ARGV.each { |f| YAML.load_stream(File.read(f)) }' "$file"
    return 0
  fi
  warn "neither python3 nor ruby found in PATH; cannot validate ${file} locally"
  return 0
}

validate_manifests() {
  local file
  for file in \
    "$CLUSTER_MONITORING_FILE" \
    "$PROMETHEUSRULE_FILE" \
    "$ALERTMANAGERCONFIG_FILE" \
    "$SERVICEMONITOR_FILE"; do
    [[ -r "$file" ]] || die "manifest not found: $file"
    validate_yaml "$file" || die "invalid YAML: $file"
    log "validated ${file#"${REPO_ROOT}/"}"
  done
}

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

# read_webhook_url loads the Slack webhook into WEBHOOK_URL without printing it.
read_webhook_url() {
  local url=""
  if [[ -n "$WEBHOOK_FILE" ]]; then
    [[ -r "$WEBHOOK_FILE" ]] || die "webhook URL file is not readable: $WEBHOOK_FILE"
    [[ -s "$WEBHOOK_FILE" ]] || die "webhook URL file is empty: $WEBHOOK_FILE"
    url="$(tr -d '\r\n' < "$WEBHOOK_FILE")"
  else
    if [[ ! -t 0 ]]; then
      die "no --webhook-url-file given and stdin is not a terminal; pass --webhook-url-file <path> (or --skip-secret to reuse an existing secret)"
    fi
    read -rsp "Slack Incoming Webhook URL (input hidden): " url || die "failed to read the webhook URL"
    printf '\n' >&2
  fi
  [[ -n "$url" ]] || die "no Slack webhook URL provided"
  # A value that does not look like an Incoming Webhook is rejected before
  # anything is written. The rejected value is not echoed.
  [[ "$url" == ${WEBHOOK_PREFIX}* ]] || die "the supplied value is not a Slack Incoming Webhook URL (it must start with ${WEBHOOK_PREFIX}); the value was not printed"
  WEBHOOK_URL="$url"
}

validate_manifests

if [[ "$DRY_RUN" == true ]]; then
  log "dry run: no cluster calls will be made"
  if [[ -n "$WEBHOOK_FILE" ]]; then
    read_webhook_url
    log "webhook URL file ${WEBHOOK_FILE} looks valid (value not displayed)"
  elif [[ "$SKIP_SECRET" == true ]]; then
    log "secret/${SECRET_NAME} would be reused as-is (--skip-secret)"
  else
    warn "no --webhook-url-file: a real run would prompt for the webhook URL, or reuse secret/${SECRET_NAME} if it already exists"
  fi
  if [[ "$SKIP_CLUSTER_CONFIG" == true ]]; then
    log "would leave ${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG} untouched (--skip-cluster-config)"
  else
    log "would create or merge ${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG} (enableUserWorkload: true)"
  fi
  log "would apply ${SERVICEMONITOR_FILE#"${REPO_ROOT}/"}"
  log "would apply ${PROMETHEUSRULE_FILE#"${REPO_ROOT}/"}"
  log "would apply ${ALERTMANAGERCONFIG_FILE#"${REPO_ROOT}/"}"
  log "would wait for statefulsets prometheus-user-workload and thanos-ruler-user-workload"
  log "dry run OK"
  exit 0
fi

SERVER="$(oc config view --minify -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null || true)"
log "target cluster: ${SERVER:-unknown}"
log "target namespace: ${NAMESPACE}"

# Fail before touching the cluster when the webhook cannot possibly be sourced:
# --skip-secret needs the Secret to already exist, and a hidden prompt needs a
# terminal. Everything below this point mutates cluster state.
if [[ "$SKIP_SECRET" == true ]]; then
  oc_ns get secret "$SECRET_NAME" >/dev/null 2>&1 \
    || die "secret/${SECRET_NAME} does not exist in ${NAMESPACE}; drop --skip-secret to create it"
elif [[ -z "$WEBHOOK_FILE" ]] && ! oc_ns get secret "$SECRET_NAME" >/dev/null 2>&1 && [[ ! -t 0 ]]; then
  die "no --webhook-url-file given and stdin is not a terminal; pass --webhook-url-file <path> (or --skip-secret to reuse an existing secret)"
fi

# user_workload_enabled reports whether the cluster-scoped ConfigMap already
# turns on user-workload monitoring.
user_workload_enabled() {
  oc get configmap "$CLUSTER_MONITORING_CONFIG" --namespace "$CLUSTER_MONITORING_NAMESPACE" \
    -o jsonpath='{.data.config\.yaml}' 2>/dev/null | grep -qE '^[[:space:]]*enableUserWorkload:[[:space:]]*true'
}

user_alertmanagerconfig_enabled() {
  oc get configmap "$CLUSTER_MONITORING_CONFIG" --namespace "$CLUSTER_MONITORING_NAMESPACE" \
    -o jsonpath='{.data.config\.yaml}' 2>/dev/null | grep -qE '^[[:space:]]*enableUserAlertmanagerConfig:[[:space:]]*true'
}

# ensure_cluster_monitoring_config enables user-workload monitoring. The
# ConfigMap is cluster-scoped and an admin may already keep settings in it
# (retention, resources, affinity, ...), so an existing object is never
# overwritten: the two keys this project needs are deep-merged into whatever is
# already there and unrelated keys are preserved.
ensure_cluster_monitoring_config() {
  if ! oc get configmap "$CLUSTER_MONITORING_CONFIG" --namespace "$CLUSTER_MONITORING_NAMESPACE" >/dev/null 2>&1; then
    log "creating ${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG} with enableUserWorkload: true"
    oc apply -f "$CLUSTER_MONITORING_FILE"
    return
  fi

  if user_workload_enabled && user_alertmanagerconfig_enabled; then
    log "${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG} already enables user-workload monitoring; leaving it untouched"
    return
  fi

  if ! command -v python3 >/dev/null 2>&1; then
    warn "${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG} exists but needs a merge, and python3 is not installed"
    warn "add these keys under its data[\"config.yaml\"] by hand, then re-run with --skip-cluster-config:"
    sed -n '/^data:/,$p' "$CLUSTER_MONITORING_FILE" >&2
    die "cannot merge ${CLUSTER_MONITORING_CONFIG} safely without python3"
  fi

  local merge_py existing merged
  merge_py="$(cat <<'PY'
import sys

import yaml

with open(sys.argv[1]) as fh:
    # data["config.yaml"] itself holds a YAML document as a string.
    desired = yaml.safe_load(yaml.safe_load(fh)["data"]["config.yaml"])

current = yaml.safe_load(sys.stdin) or {}


def deep_merge(base, override):
    if isinstance(base, dict) and isinstance(override, dict):
        merged = dict(base)
        for key, value in override.items():
            merged[key] = deep_merge(base.get(key), value) if key in base else value
        return merged
    return override


sys.stdout.write(
    yaml.safe_dump(deep_merge(current, desired), sort_keys=False, default_flow_style=False)
)
PY
)"

  log "merging user-workload monitoring keys into existing ${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG}"
  existing="$(oc get configmap "$CLUSTER_MONITORING_CONFIG" --namespace "$CLUSTER_MONITORING_NAMESPACE" -o jsonpath='{.data.config\.yaml}')"
  merged="$(printf '%s\n' "$existing" | python3 -c "$merge_py" "$CLUSTER_MONITORING_FILE")" || die "failed to merge ${CLUSTER_MONITORING_CONFIG}"
  local tmp_cfg
  tmp_cfg="$(mktemp)"
  chmod 600 "$tmp_cfg"
  printf '%s\n' "$merged" > "$tmp_cfg"
  if ! oc create configmap "$CLUSTER_MONITORING_CONFIG" --namespace "$CLUSTER_MONITORING_NAMESPACE" \
        --from-file="config.yaml=${tmp_cfg}" --dry-run=client -o yaml \
      | oc apply -f - >/dev/null; then
    rm -f "$tmp_cfg"
    die "failed to update ${CLUSTER_MONITORING_CONFIG}"
  fi
  rm -f "$tmp_cfg"
  log "merged ${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG}; unrelated keys preserved"
}

# ensure_webhook_secret stores the Slack webhook in the namespace Secret. The
# value is written to an owner-only temp file and passed via --from-file=url=...,
# so it never appears in argv, in a log line, in shell history, or in output.
ensure_webhook_secret() {
  if [[ "$SKIP_SECRET" == true ]]; then
    oc_ns get secret "$SECRET_NAME" >/dev/null 2>&1 \
      || die "secret/${SECRET_NAME} does not exist in ${NAMESPACE}; drop --skip-secret to create it"
    log "reusing existing secret/${SECRET_NAME} (--skip-secret); leaving it untouched"
    return
  fi

  if [[ -z "$WEBHOOK_FILE" ]] && oc_ns get secret "$SECRET_NAME" >/dev/null 2>&1; then
    log "secret/${SECRET_NAME} already exists; leaving it untouched (pass --webhook-url-file to rotate the URL)"
    return
  fi

  read_webhook_url

  log "writing secret/${SECRET_NAME} in ${NAMESPACE} (the URL is never printed)"
  local tmp_secret
  tmp_secret="$(mktemp)"
  chmod 600 "$tmp_secret"
  printf '%s' "$WEBHOOK_URL" > "$tmp_secret"
  if ! oc_ns create secret generic "$SECRET_NAME" \
    --from-file="url=${tmp_secret}" --dry-run=client -o yaml \
    | oc_ns apply -f - >/dev/null; then
    rm -f "$tmp_secret"
    die "failed to create/update secret/${SECRET_NAME}"
  fi
  rm -f "$tmp_secret"
  log "secret/${SECRET_NAME} created/updated"
}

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

statefulset_ready() {
  local name="$1" ready total
  ready="$(oc --namespace "$UWM_NAMESPACE" get statefulset "$name" -o jsonpath='{.status.readyReplicas}' 2>/dev/null || true)"
  total="$(oc --namespace "$UWM_NAMESPACE" get statefulset "$name" -o jsonpath='{.spec.replicas}' 2>/dev/null || true)"
  [[ "${ready:-0}" -ge 1 && "${ready:-0}" -eq "${total:-0}" ]]
}

if [[ "$SKIP_CLUSTER_CONFIG" == true ]]; then
  log "leaving ${CLUSTER_MONITORING_NAMESPACE}/${CLUSTER_MONITORING_CONFIG} untouched (--skip-cluster-config)"
  if ! user_workload_enabled; then
    warn "user-workload monitoring is not enabled on this cluster; the ServiceMonitor and alert rules will not evaluate until it is"
  fi
else
  ensure_cluster_monitoring_config
fi

ensure_webhook_secret

log "applying ServiceMonitor hcp-perf-web"
apply_manifest "$SERVICEMONITOR_FILE"

log "applying PrometheusRule hcp-perf-health"
apply_manifest "$PROMETHEUSRULE_FILE"

log "applying AlertmanagerConfig hcp-perf-slack"
apply_manifest "$ALERTMANAGERCONFIG_FILE"

log "waiting for openshift-user-workload-monitoring statefulsets (up to 300s)"
for sts in prometheus-user-workload thanos-ruler-user-workload; do
  if ! wait_until 300 statefulset_ready "$sts"; then
    oc --namespace "$UWM_NAMESPACE" get pods >&2 || true
    die "statefulset/${sts} in ${UWM_NAMESPACE} did not become Ready within 300s"
  fi
  log "statefulset/${sts} is Ready"
done

log "monitoring objects in ${NAMESPACE}:"
oc --namespace "$NAMESPACE" get servicemonitor,prometheusrule,alertmanagerconfig -l app=hcp-perf-web

oc --namespace "$NAMESPACE" get secret "$SECRET_NAME" >/dev/null 2>&1 \
  || die "secret/${SECRET_NAME} is missing from ${NAMESPACE}"
log "secret/${SECRET_NAME} is present (contents not displayed)"

am_status="$(oc --namespace "$NAMESPACE" get alertmanagerconfig hcp-perf-slack \
  -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}' 2>/dev/null || true)"
if [[ -n "$am_status" ]]; then
  log "alertmanagerconfig/hcp-perf-slack conditions: ${am_status}"
else
  warn "alertmanagerconfig/hcp-perf-slack has no status yet; it usually reports Accepted within a minute"
fi

log "alerting setup complete"

cat <<'EOF'

Confirm end to end with a throwaway rule that fires immediately, then delete it:

  oc --namespace hypershift-lifecycle-perf apply -f - <<'YAML'
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: hcp-perf-alert-test
  namespace: hypershift-lifecycle-perf
  labels:
    app: hcp-perf-web
spec:
  groups:
    - name: hcp-perf.alerttest
      rules:
        - alert: HCPPerfAlertTest
          expr: vector(1)
          labels:
            severity: warning
            service: hcp-lifecycle-perf
          annotations:
            summary: "hcp-perf Slack test alert"
            description: "Fire-and-forget alert from deploy/scripts/setup-alerting.sh"
YAML

  # The alert should land in #team-ocp-hypershift-alerts within a couple of
  # minutes; deleting the rule resolves it (sendResolved: true posts a green
  # "RESOLVED" message).
  oc --namespace hypershift-lifecycle-perf delete prometheusrule hcp-perf-alert-test

See deploy/monitoring/README.md for the verification commands and alert table.
EOF
