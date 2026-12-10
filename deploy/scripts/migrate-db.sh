#!/usr/bin/env bash
#
# Migrate the hypershift-lifecycle-perf postgres data from one OpenShift
# management cluster to another (or between two namespaces on one cluster).
#
# Both kubeconfigs must be supplied explicitly so this never dumps from, or
# restores into, the wrong cluster. Nothing here is secret: pg_dump/pg_restore
# run inside the postgres pods and read POSTGRESQL_USER/POSTGRESQL_DATABASE
# from their own environment, so no credential or DATABASE_URL is ever read
# or printed.
#
set -euo pipefail

NAMESPACE="hypershift-lifecycle-perf"
SRC_KUBECONFIG=""
DST_KUBECONFIG=""
SRC_NAMESPACE=""
DST_NAMESPACE=""
DUMP_FILE=""
DUMP_KEEP=false
DUMP_VALID=false
ALLOW_UNSUSPENDED=false

SRC_POD=""
DST_POD=""

CRONJOB="hcp-perf-scraper"
WEB_DEPLOYMENT="hcp-perf-web"
WEB_APP_LABEL="hcp-perf-web"
SCALED_WEB=false
WEB_REPLICAS=""

# Tables compared side by side after the restore.
TABLES="prow_runs cluster_timings milestone_timings pod_timings teardown_timings prom_observations prom_histograms"

usage() {
  cat <<'EOF'
usage: migrate-db.sh --source-kubeconfig <path> --target-kubeconfig <path> [flags]

Copy the hypershift-lifecycle-perf postgres data (prow_runs, timings and prom
tables) from a source cluster to a target cluster with pg_dump/pg_restore:

  deploy/scripts/migrate-db.sh \
    --source-kubeconfig ~/.kube/hcpperf-source \
    --target-kubeconfig ~/.kube/hcpperf-target

cronjob/hcp-perf-scraper must already be suspended on the target (see
deploy-openshift.sh --suspend-cronjob) and deployment/hcp-perf-web is scaled to
zero for the duration of the restore, so nothing writes to the database while
pg_restore drops and recreates the tables. Row counts are compared table by
table once the restore finishes and the migration fails on any mismatch.

flags:
  --source-kubeconfig <path>  kubeconfig of the cluster to dump from (required)
  --target-kubeconfig <path>  kubeconfig of the cluster to restore into (required)
  --namespace <ns>            namespace used on both clusters
                              (default: hypershift-lifecycle-perf)
  --source-namespace <ns>     source namespace (default: --namespace)
  --target-namespace <ns>     target namespace (default: --namespace)
  --dump-file <path>          keep the pg_dump archive at <path>; without this
                              flag a temporary file is used and deleted on exit
  --allow-unsuspended         continue even when cronjob/hcp-perf-scraper is
                              not suspended (risks concurrent writes during the
                              restore and a row-count mismatch)
  -h, --help                  show this help

The dump is removed on exit unless --dump-file is given, and also removed when
the run fails so a truncated archive is never mistaken for a good one.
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

src_oc() {
  oc --kubeconfig "$SRC_KUBECONFIG" --namespace "$SRC_NAMESPACE" "$@"
}

dst_oc() {
  oc --kubeconfig "$DST_KUBECONFIG" --namespace "$DST_NAMESPACE" "$@"
}

# cleanup always puts the target back the way it was found: deployment/hcp-perf-web
# is scaled back up if this script scaled it down, and a dump file is only kept
# when it was requested and the dump completed.
cleanup() {
  local status=$?
  trap - EXIT
  if [[ "$SCALED_WEB" == true ]]; then
    warn "restoring deployment/${WEB_DEPLOYMENT} to ${WEB_REPLICAS} replica(s)"
    if ! oc --kubeconfig "$DST_KUBECONFIG" --namespace "$DST_NAMESPACE" \
      scale deployment "$WEB_DEPLOYMENT" --replicas="$WEB_REPLICAS" >/dev/null; then
      warn "could not scale deployment/${WEB_DEPLOYMENT} back to ${WEB_REPLICAS} replica(s); scale it manually"
    fi
    SCALED_WEB=false
  fi
  if [[ -n "$DUMP_FILE" && -f "$DUMP_FILE" ]]; then
    if [[ "$DUMP_KEEP" == true && "$DUMP_VALID" == true ]]; then
      printf 'dump archive kept at %s\n' "$DUMP_FILE"
    else
      rm -f "$DUMP_FILE"
    fi
  fi
  exit "$status"
}

trap cleanup EXIT
trap 'printf "error: migrate-db failed (line %s)\n" "$LINENO" >&2' ERR

while (( $# > 0 )); do
  case "$1" in
    --source-kubeconfig)
      [[ $# -ge 2 && -n "$2" ]] || die "--source-kubeconfig requires a path"
      SRC_KUBECONFIG="$2"
      shift 2
      ;;
    --source-kubeconfig=*)
      SRC_KUBECONFIG="${1#*=}"
      [[ -n "$SRC_KUBECONFIG" ]] || die "--source-kubeconfig requires a path"
      shift
      ;;
    --target-kubeconfig)
      [[ $# -ge 2 && -n "$2" ]] || die "--target-kubeconfig requires a path"
      DST_KUBECONFIG="$2"
      shift 2
      ;;
    --target-kubeconfig=*)
      DST_KUBECONFIG="${1#*=}"
      [[ -n "$DST_KUBECONFIG" ]] || die "--target-kubeconfig requires a path"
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
    --source-namespace)
      [[ $# -ge 2 && -n "$2" ]] || die "--source-namespace requires a value"
      SRC_NAMESPACE="$2"
      shift 2
      ;;
    --source-namespace=*)
      SRC_NAMESPACE="${1#*=}"
      [[ -n "$SRC_NAMESPACE" ]] || die "--source-namespace requires a value"
      shift
      ;;
    --target-namespace)
      [[ $# -ge 2 && -n "$2" ]] || die "--target-namespace requires a value"
      DST_NAMESPACE="$2"
      shift 2
      ;;
    --target-namespace=*)
      DST_NAMESPACE="${1#*=}"
      [[ -n "$DST_NAMESPACE" ]] || die "--target-namespace requires a value"
      shift
      ;;
    --dump-file)
      [[ $# -ge 2 && -n "$2" ]] || die "--dump-file requires a path"
      DUMP_FILE="$2"
      shift 2
      ;;
    --dump-file=*)
      DUMP_FILE="${1#*=}"
      [[ -n "$DUMP_FILE" ]] || die "--dump-file requires a path"
      shift
      ;;
    --allow-unsuspended)
      ALLOW_UNSUSPENDED=true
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

if [[ -z "$SRC_KUBECONFIG" ]]; then
  usage >&2
  die "no --source-kubeconfig provided"
fi
if [[ -z "$DST_KUBECONFIG" ]]; then
  usage >&2
  die "no --target-kubeconfig provided"
fi

[[ -r "$SRC_KUBECONFIG" ]] || die "source kubeconfig is not readable: $SRC_KUBECONFIG"
[[ -r "$DST_KUBECONFIG" ]] || die "target kubeconfig is not readable: $DST_KUBECONFIG"

command -v oc >/dev/null 2>&1 || die "oc not found in PATH"

[[ -n "$NAMESPACE" ]] || die "--namespace must not be empty"
SRC_NAMESPACE="${SRC_NAMESPACE:-$NAMESPACE}"
DST_NAMESPACE="${DST_NAMESPACE:-$NAMESPACE}"
[[ -n "$SRC_NAMESPACE" ]] || die "--source-namespace must not be empty"
[[ -n "$DST_NAMESPACE" ]] || die "--target-namespace must not be empty"

# cluster_server resolves the API server in a kubeconfig's current context, so
# a source/target pair pointing at one cluster and namespace is detected before
# any pod runs.
cluster_server() {
  oc --kubeconfig "$1" config view --minify \
    -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null || true
}

SRC_SERVER="$(cluster_server "$SRC_KUBECONFIG")"
DST_SERVER="$(cluster_server "$DST_KUBECONFIG")"
[[ -n "$SRC_SERVER" ]] || die "cannot resolve a cluster server from ${SRC_KUBECONFIG} (is the current context valid?)"
[[ -n "$DST_SERVER" ]] || die "cannot resolve a cluster server from ${DST_KUBECONFIG} (is the current context valid?)"

if [[ "$SRC_SERVER" == "$DST_SERVER" && "$SRC_NAMESPACE" == "$DST_NAMESPACE" ]]; then
  die "source and target are the same cluster (${SRC_SERVER}) and namespace (${SRC_NAMESPACE}); refusing to restore a dump over its own source"
fi

log "source cluster: ${SRC_SERVER} (namespace ${SRC_NAMESPACE})"
log "target cluster: ${DST_SERVER} (namespace ${DST_NAMESPACE})"
if [[ "$SRC_SERVER" == "$DST_SERVER" ]]; then
  log "source and target share a cluster; migrating between namespaces"
fi

# search_postgres_pod finds the one running, ready postgres pod for a
# cluster/namespace pair and sets POSTGRES_POD. It writes diagnostics to stderr
# only, so a caller may capture stdout if it ever needs to.
search_postgres_pod() {
  local kc="$1" ns="$2" pods count pod ready p
  pods="$(oc --kubeconfig "$kc" --namespace "$ns" get pods -l app=postgres \
    --field-selector=status.phase=Running \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null)" || {
    printf 'error: cannot list pods in namespace %s (kubeconfig %s)\n' "$ns" "$kc" >&2
    return 1
  }
  count=0
  pod=""
  for p in $pods; do
    count=$(( count + 1 ))
    pod="$p"
  done
  if [[ $count -eq 0 ]]; then
    printf 'error: no running postgres pod (label app=postgres) in namespace %s\n' "$ns" >&2
    return 1
  fi
  if [[ $count -gt 1 ]]; then
    printf 'error: expected one running postgres pod in namespace %s, found %s: %s\n' \
      "$ns" "$count" "$(printf '%s' "$pods" | tr '\n' ' ')" >&2
    return 1
  fi
  ready="$(oc --kubeconfig "$kc" --namespace "$ns" get pod "$pod" \
    -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)"
  if [[ "$ready" != "True" ]]; then
    printf 'error: postgres pod %s in namespace %s is not Ready\n' "$pod" "$ns" >&2
    return 1
  fi
  POSTGRES_POD="$pod"
}

POSTGRES_POD=""
search_postgres_pod "$SRC_KUBECONFIG" "$SRC_NAMESPACE" || exit 1
SRC_POD="$POSTGRES_POD"
POSTGRES_POD=""
search_postgres_pod "$DST_KUBECONFIG" "$DST_NAMESPACE" || exit 1
DST_POD="$POSTGRES_POD"

log "source postgres pod: ${SRC_POD}"
log "target postgres pod: ${DST_POD}"

# scraper_jobs_owned_by_cronjob lists jobs created by cronjob/hcp-perf-scraper
# (including deploy-openshift.sh backfills, which share the name prefix) that
# still have running pods: those are writers that must not run during a restore.
scraper_jobs_owned_by_cronjob() {
  local raw
  raw="$(dst_oc get jobs -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.active}{"\n"}{end}' 2>/dev/null)" || {
    printf 'error: cannot list jobs in namespace %s\n' "$DST_NAMESPACE" >&2
    return 1
  }
  printf '%s\n' "$raw" | awk -F'\t' '$1 ~ /^hcp-perf-scraper-/ && $2 ~ /^[0-9]+$/ && $2 + 0 > 0 { print $1 }'
}

# A restore drops tables with --clean, so the target must not be written to.
suspend_patch="{\"spec\":{\"suspend\":true}}"
if ! dst_oc get cronjob "$CRONJOB" >/dev/null 2>&1; then
  warn "cronjob/${CRONJOB} not found in ${DST_NAMESPACE}; there are no scheduled scrapes to suspend"
else
  suspend="$(dst_oc get cronjob "$CRONJOB" -o jsonpath='{.spec.suspend}' 2>/dev/null || true)"
  if [[ "$suspend" != "true" ]]; then
    if [[ "$ALLOW_UNSUSPENDED" != true ]]; then
      printf 'error: cronjob/%s is not suspended in namespace %s (spec.suspend=%s)\n' \
        "$CRONJOB" "$DST_NAMESPACE" "${suspend:-unset}" >&2
      printf "suspend it first:\n  oc --kubeconfig %s --namespace %s patch cronjob %s --type=merge -p '%s'\n" \
        "$DST_KUBECONFIG" "$DST_NAMESPACE" "$CRONJOB" "$suspend_patch" >&2
      printf 'or re-run with --allow-unsuspended to accept concurrent writes during the restore\n' >&2
      exit 1
    fi
    warn "cronjob/${CRONJOB} is not suspended; continuing because --allow-unsuspended was given"
  else
    log "cronjob/${CRONJOB} is suspended"
  fi
fi

active_jobs="$(scraper_jobs_owned_by_cronjob)" || exit 1
if [[ -n "$active_jobs" ]]; then
  if [[ "$ALLOW_UNSUSPENDED" != true ]]; then
    printf 'error: scraper job(s) still running in namespace %s:\n' "$DST_NAMESPACE" >&2
    printf '%s\n' "$active_jobs" | sed 's/^/  /' >&2
    printf 'wait for them to finish, or delete them:\n  oc --kubeconfig %s --namespace %s delete job %s\n' \
      "$DST_KUBECONFIG" "$DST_NAMESPACE" "$(printf '%s' "$active_jobs" | tr '\n' ' ' | sed 's/ $//')" >&2
    exit 1
  fi
  warn "scraper job(s) still running (--allow-unsuspended): $(printf '%s' "$active_jobs" | tr '\n' ' ')"
fi

if [[ -n "$DUMP_FILE" ]]; then
  DUMP_KEEP=true
  if [[ -d "$DUMP_FILE" ]]; then
    die "--dump-file is a directory: $DUMP_FILE"
  fi
  dump_dir="$(dirname "$DUMP_FILE")"
  if [[ ! -d "$dump_dir" ]]; then
    die "dump file directory does not exist: $dump_dir"
  fi
else
  DUMP_FILE="$(mktemp "${TMPDIR:-/tmp}/hcpperf-migrate.XXXXXX")" || die "mktemp failed"
fi

log "dumping from pod ${SRC_POD} (this can take a while for a large database)"
# The pod's own environment supplies the user and database, so this script never
# handles a credential.
# shellcheck disable=SC2016
if ! oc --kubeconfig "$SRC_KUBECONFIG" --namespace "$SRC_NAMESPACE" exec "$SRC_POD" -- \
  sh -c 'pg_dump -U "$POSTGRESQL_USER" -Fc "$POSTGRESQL_DATABASE"' > "$DUMP_FILE"; then
  die "pg_dump failed in pod ${SRC_POD} (namespace ${SRC_NAMESPACE})"
fi

[[ -s "$DUMP_FILE" ]] || die "dump file is empty: $DUMP_FILE"
magic="$(head -c 5 "$DUMP_FILE" 2>/dev/null || true)"
[[ "$magic" == "PGDMP" ]] || die "dump file is not a pg_dump custom-format archive (magic '${magic}')"
DUMP_VALID=true

dump_bytes="$(wc -c < "$DUMP_FILE" | tr -d '[:space:]')"
if command -v du >/dev/null 2>&1; then
  log "dump complete: ${dump_bytes} bytes ($(du -h "$DUMP_FILE" | awk '{print $1}')) -> ${DUMP_FILE}"
else
  log "dump complete: ${dump_bytes} bytes -> ${DUMP_FILE}"
fi

web_replicas() {
  dst_oc get deployment "$WEB_DEPLOYMENT" -o jsonpath='{.spec.replicas}' 2>/dev/null || true
}

# quiesce_target_web scales deployment/hcp-perf-web to zero and waits for its
# pods to disappear, so pg_restore's DROP TABLE is not blocked by open
# connections. cleanup restores the original replica count.
quiesce_target_web() {
  local replicas remaining waited=0
  if ! dst_oc get deployment "$WEB_DEPLOYMENT" >/dev/null 2>&1; then
    log "deployment/${WEB_DEPLOYMENT} not found in ${DST_NAMESPACE}; nothing to scale down"
    return 0
  fi
  replicas="$(web_replicas)"
  replicas="${replicas:-1}"
  if [[ "$replicas" == "0" ]]; then
    log "deployment/${WEB_DEPLOYMENT} already has 0 replicas"
    return 0
  fi
  WEB_REPLICAS="$replicas"
  SCALED_WEB=true
  log "scaling deployment/${WEB_DEPLOYMENT} to 0 (was ${WEB_REPLICAS})"
  dst_oc scale deployment "$WEB_DEPLOYMENT" --replicas=0 >/dev/null
  while :; do
    remaining="$(dst_oc get pods -l "app=${WEB_APP_LABEL}" \
      -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null || true)"
    if [[ -z "$remaining" ]]; then
      break
    fi
    if (( waited >= 180 )); then
      die "deployment/${WEB_DEPLOYMENT} pods are still terminating after ${waited}s: $(printf '%s' "$remaining" | tr '\n' ' ')"
    fi
    sleep 3
    waited=$(( waited + 3 ))
  done
  log "deployment/${WEB_DEPLOYMENT} has no running pods"
}

quiesce_target_web

log "closing leftover connections to the target database"
# shellcheck disable=SC2016
if ! dst_oc exec "$DST_POD" -- sh -c \
  'psql -U "$POSTGRESQL_USER" -d "$POSTGRESQL_DATABASE" -tA -v ON_ERROR_STOP=1 -c "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()"' >/dev/null; then
  warn "could not close leftover database connections; the restore may block on locks"
fi

log "restoring dump into pod ${DST_POD}"
# pg_restore exits 1 for non-fatal warnings (for example an object it could not
# drop). That is tolerated on purpose: --exit-on-error would abort the restore
# halfway, while the row-count comparison below is the real gate.
# shellcheck disable=SC2016
restore_status=0
set +e
oc --kubeconfig "$DST_KUBECONFIG" --namespace "$DST_NAMESPACE" exec -i "$DST_POD" -- \
  sh -c 'pg_restore -U "$POSTGRESQL_USER" -d "$POSTGRESQL_DATABASE" --clean --if-exists --no-owner --no-privileges' \
  < "$DUMP_FILE"
restore_status=$?
set -e
case "$restore_status" in
  0)
    log "pg_restore finished cleanly"
    ;;
  1)
    warn "pg_restore finished with warnings (exit 1); the row counts below decide whether the restore is good"
    ;;
  *)
    die "pg_restore failed with exit code ${restore_status}"
    ;;
esac

# psql_count prints the row count for one table, or fails when the table is
# missing (for example when the restore did not create it).
psql_count() {
  local kc="$1" ns="$2" pod="$3" table="$4" out
  # shellcheck disable=SC2016
  out="$(oc --kubeconfig "$kc" --namespace "$ns" exec "$pod" -- \
    sh -c "psql -U \"\$POSTGRESQL_USER\" -d \"\$POSTGRESQL_DATABASE\" -tA -v ON_ERROR_STOP=1 -c 'SELECT count(*) FROM ${table};'" 2>/dev/null)" || return 1
  out="$(printf '%s' "$out" | tr -d '[:space:]')"
  case "$out" in
    ''|*[!0-9]*) return 1 ;;
  esac
  printf '%s\n' "$out"
}

log "comparing row counts"
printf '%-26s %12s %12s\n' "table" "source" "target"
printf '%-26s %12s %12s\n' "--------------------------" "------------" "------------"
mismatches=""
for table in $TABLES; do
  src_rows="$(psql_count "$SRC_KUBECONFIG" "$SRC_NAMESPACE" "$SRC_POD" "$table")" \
    || die "cannot read the row count for ${table} from the source (does the table exist?)"
  dst_rows="$(psql_count "$DST_KUBECONFIG" "$DST_NAMESPACE" "$DST_POD" "$table")" \
    || die "cannot read the row count for ${table} from the target (was the table restored?)"
  printf '%-26s %12s %12s\n' "$table" "$src_rows" "$dst_rows"
  if [[ "$src_rows" != "$dst_rows" ]]; then
    mismatches="${mismatches} ${table}"
  fi
done

if [[ -n "$mismatches" ]]; then
  die "row counts differ for:${mismatches}"
fi
log "row counts match for all tables"

# Bring the web deployment back before reporting success so the dashboard is
# serving again by the time this returns; cleanup only scales, it does not wait.
if [[ "$SCALED_WEB" == true ]]; then
  log "scaling deployment/${WEB_DEPLOYMENT} back to ${WEB_REPLICAS} replica(s)"
  dst_oc scale deployment "$WEB_DEPLOYMENT" --replicas="$WEB_REPLICAS" >/dev/null
  SCALED_WEB=false
  dst_oc rollout status deployment "$WEB_DEPLOYMENT" --timeout=300s
fi

log "migration complete"
