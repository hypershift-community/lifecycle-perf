# Monitoring & Slack alerting for hypershift-lifecycle-perf

Watches the dashboard, the scraper and the database from inside the management
cluster and pages `#team-ocp-hypershift-alerts` in Slack when something breaks.

Nothing in this directory is a credential: the Slack Incoming Webhook URL lives
only in `secret/slack-alertmanager-webhook` in the app namespace, and
[`deploy/scripts/setup-alerting.sh`](../scripts/setup-alerting.sh) creates that
secret from a file on disk or a hidden prompt.

## Architecture

```
ServiceMonitor hcp-perf-web  (deploy/openshift/servicemonitor.yaml)
        |  scrapes /metrics on the hcp-perf-web Service
        v
Prometheus (prometheus-user-workload, openshift-user-workload-monitoring)
        v
Thanos Ruler (thanos-ruler-user-workload) evaluates PrometheusRule hcp-perf-health
        |  app hcp_perf_* metrics AND platform kube_* / kubelet_volume_stats_* metrics
        v
Alertmanager (user-workload) applies AlertmanagerConfig hcp-perf-slack
        v
Slack #team-ocp-hypershift-alerts
```

Three pieces of cluster configuration make that chain work:

- `cluster-monitoring-config.yaml` turns on `enableUserWorkload` and
  `alertmanagerMain.enableUserAlertmanagerConfig` in `openshift-monitoring`, so a
  `ServiceMonitor`/`PrometheusRule`/`AlertmanagerConfig` in an ordinary namespace
  is actually honoured.
- `prometheusrule.yaml` defines the six alerts below. It intentionally has no
  `openshift.io/prometheus-rule-evaluation-scope: leaf-prometheus` label: rules
  without it are evaluated by Thanos Ruler, which can see both the user-workload
  `hcp_perf_*` metrics and the platform `kube_deployment_*`, `kube_job_*` and
  `kubelet_volume_stats_*` metrics.
- `alertmanagerconfig.yaml` routes anything labeled `service=hcp-lifecycle-perf`
  to the Slack receiver.

## Slack Incoming Webhook

1. In Slack, open the HyperShift workspace and add an **Incoming Webhook**
   integration for `#team-ocp-hypershift-alerts` (Apps -> Incoming Webhooks ->
   Add New Webhook to Workspace).
2. Copy the URL it gives you (`https://hooks.slack.com/services/...`) into a file
   on the workstation that runs the setup, mode `600`, e.g.
   `~/.config/hcpperf/slack-webhook`.
3. Do not commit that file, paste it into a ticket, or put it in a manifest. It is
   a credential.

## Automated setup (recommended)

[`deploy/scripts/setup-alerting.sh`](../scripts/setup-alerting.sh) does the whole
thing in one idempotent run: enables user-workload monitoring (creating or
merging `openshift-monitoring/cluster-monitoring-config`), writes the webhook
into `secret/slack-alertmanager-webhook`, applies the `ServiceMonitor`,
`PrometheusRule` and `AlertmanagerConfig`, and waits for the user-workload
Prometheus and Thanos Ruler to become Ready.

```bash
deploy/scripts/setup-alerting.sh --kubeconfig /path/to/kubeconfig \
  --webhook-url-file ~/.config/hcpperf/slack-webhook
```

- `--kubeconfig <path>` kubeconfig to use (default: `$KUBECONFIG`; required unless `--dry-run`)
- `--namespace <ns>` target namespace (default: `hypershift-lifecycle-perf`)
- `--webhook-url-file <path>` file holding the Slack Incoming Webhook URL; read from disk only, never printed
- `--skip-cluster-config` leave `openshift-monitoring/cluster-monitoring-config` untouched (it is managed elsewhere, e.g. GitOps)
- `--skip-secret` reuse an existing `secret/slack-alertmanager-webhook` without modifying it
- `--dry-run` validate the manifests and print the planned actions without contacting the cluster

Without `--webhook-url-file` or `--skip-secret`, an existing secret is left as
is; if it does not exist yet the script prompts for the URL with a hidden read
(and fails rather than hang when stdin is not a terminal). The URL is validated
against the `https://hooks.slack.com/services/` prefix before anything is
stored, and is never echoed, logged or put on a command line.

## Verify

```bash
# Scrape target is healthy (user-workload Prometheus sees the ServiceMonitor).
oc --namespace hypershift-lifecycle-perf get servicemonitor hcp-perf-web -o yaml

# The rule group and all six alerts are loaded.
oc --namespace hypershift-lifecycle-perf get prometheusrule hcp-perf-health \
  -o jsonpath='{range .spec.groups[*].rules[*]}{.alert}{"\n"}{end}'

# Alertmanager accepted the config (conditions: Accepted=True, Reconciled=True).
oc --namespace hypershift-lifecycle-perf get alertmanagerconfig hcp-perf-slack \
  -o jsonpath='{range .status.conditions[*]}{.type}={.status}{"\n"}{end}'

# The user-workload Prometheus/Thanos Ruler are running.
oc --namespace openshift-user-workload-monitoring get statefulset
```

End-to-end test: apply a throwaway rule that fires immediately, confirm the Slack
message, then delete it (deleting resolves the alert, so a green "RESOLVED" post
also confirms `sendResolved`):

```bash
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
            description: "Fire-and-forget alert from deploy/monitoring/README.md"
YAML

oc --namespace hypershift-lifecycle-perf delete prometheusrule hcp-perf-alert-test
```

`setup-alerting.sh` prints the same snippet when it finishes.

## Alerts

| Alert | Severity | Fires when | Why |
|---|---|---|---|
| `HCPPerfWebDown` | critical | `kube_deployment_status_replicas_available{deployment="hcp-perf-web"} < 1` for 5m | Dashboard has no serving replica |
| `HCPPerfDatabaseDown` | critical | `hcp_perf_db_up == 0` for 5m | App cannot reach PostgreSQL; queries and scrapes fail |
| `HCPPerfMetricsScrapeMissing` | warning | `absent(hcp_perf_db_up)` for 10m | Prometheus is not scraping the app at all (UWM off, ServiceMonitor gone, pod never serving) |
| `HCPPerfScrapeStale` | warning | `hcp_perf_scrape_lag_seconds > 5400` for 10m | CronJob runs every 30m; >5400s is about three missed cycles |
| `HCPPerfScraperJobFailed` | warning | `>= 2` failed `hcp-perf-scraper-*` Jobs started within the last 2h (`kube_job_status_failed > 0` + `kube_job_status_start_time`) for 1m | Repeated scraper failures; one transient GCS hiccup is tolerated |
| `HCPPerfPostgresPVCAlmostFull` | warning | `kubelet_volume_stats_available_bytes / kubelet_volume_stats_capacity_bytes < 0.20` on `postgres-data` for 10m | PostgreSQL stops accepting writes when the volume fills |

All six carry `service: hcp-lifecycle-perf`, which is what the Slack route
matches on. Routing is grouped by `alertname` and `severity`, waits 30s to batch
flaps, re-sends a still-firing alert every 6 hours, and posts a resolution
message when an alert clears.

## Secret hygiene

- The webhook lives only in `secret/slack-alertmanager-webhook`; this repo,
  `prometheusrule.yaml` and `alertmanagerconfig.yaml` reference the secret's key,
  never its value.
- Rotate it by re-running `setup-alerting.sh --webhook-url-file <new-file>`; a new
  version of the Secret is written and the Alertmanager reloads it.
- `oc get secret slack-alertmanager-webhook -o yaml` prints the URL base64-encoded.
  Treat terminal scrollback and any captured output as sensitive; prefer
  `oc get secret ... >/dev/null` when in doubt.
