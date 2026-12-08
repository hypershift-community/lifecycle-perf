package store

import (
	"strings"
	"testing"
)

func TestMigrationsAreOrderedAndIdempotent(t *testing.T) {
	wantNames := []string{
		"001_init.sql",
		"002_prom_observations.sql",
		"003_pod_and_teardown.sql",
		"004_sre_observability.sql",
		"005_scraper_heartbeat.sql",
		"006_prom_histograms.sql",
		"007_stream_filtering.sql",
	}
	if len(migrations) != len(wantNames) {
		t.Fatalf("got %d migrations, want %d", len(migrations), len(wantNames))
	}
	for i, want := range wantNames {
		if got := migrations[i].name; got != want {
			t.Errorf("migration %d = %q, want %q", i, got, want)
		}
		if strings.TrimSpace(migrations[i].sql) == "" {
			t.Errorf("migration %q has empty SQL", want)
		}
		if !strings.Contains(migrations[i].sql, "IF NOT EXISTS") {
			t.Errorf("migration %q is not idempotent", want)
		}
	}
}

func TestPodAndTeardownMigrationDefinesTablesAndIndexes(t *testing.T) {
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS pod_timings",
		"UNIQUE (build_id, cluster_name, pod_name)",
		"idx_pod_timings_component",
		"idx_pod_timings_build_cluster",
		"CREATE TABLE IF NOT EXISTS teardown_timings",
		"UNIQUE (build_id, cluster_name)",
		"idx_teardown_timings_variant",
		"idx_teardown_timings_build",
	} {
		if !strings.Contains(migration003PodAndTeardownSQL, want) {
			t.Errorf("003_pod_and_teardown.sql missing %q", want)
		}
	}
}

func TestSREObservabilityMigrationDefinesColumnsIndexesAndViews(t *testing.T) {
	for _, want := range []string{
		"ALTER TABLE pod_timings ADD COLUMN IF NOT EXISTS flapped BOOLEAN NOT NULL DEFAULT FALSE",
		"ALTER TABLE pod_timings ADD COLUMN IF NOT EXISTS restart_reason TEXT NOT NULL DEFAULT ''",
		"idx_pod_timings_flapped",
		"idx_pod_timings_build_flapped",
		"idx_cluster_timings_release",
		"idx_prow_runs_result_started",
		"idx_milestone_timings_milestone_transition",
		"CREATE OR REPLACE VIEW v_run_outcomes",
		"CREATE OR REPLACE VIEW v_cluster_milestones",
		"CREATE OR REPLACE VIEW v_phase_durations",
		"'no_clusters'",
		"'aborted'",
		"GREATEST(EXTRACT(EPOCH FROM (phase_end - phase_start)), 0)",
	} {
		if !strings.Contains(migration004SREObservabilitySQL, want) {
			t.Errorf("004_sre_observability.sql missing %q", want)
		}
	}
}

func TestSREObservabilityMigrationIsIdempotent(t *testing.T) {
	for _, want := range []string{
		"ADD COLUMN IF NOT EXISTS",
		"CREATE INDEX IF NOT EXISTS",
		"DROP VIEW IF EXISTS v_run_outcomes",
		"DROP VIEW IF EXISTS v_cluster_milestones",
		"DROP VIEW IF EXISTS v_phase_durations",
	} {
		if !strings.Contains(migration004SREObservabilitySQL, want) {
			t.Errorf("004_sre_observability.sql not idempotent: missing %q", want)
		}
	}
}

func TestScraperHeartbeatMigrationDefinesSingleRowTable(t *testing.T) {
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS scraper_heartbeat",
		"id              SMALLINT PRIMARY KEY CHECK (id = 1)",
		"last_scraped_at TIMESTAMPTZ NOT NULL",
		"discovered      INTEGER NOT NULL DEFAULT 0",
		"scraped         INTEGER NOT NULL DEFAULT 0",
		"failed          INTEGER NOT NULL DEFAULT 0",
	} {
		if !strings.Contains(migration005ScraperHeartbeatSQL, want) {
			t.Errorf("005_scraper_heartbeat.sql missing %q", want)
		}
	}
}

func TestPromHistogramsMigrationDefinesTableAndIndex(t *testing.T) {
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS prom_histograms",
		"sample_count  BIGINT NOT NULL",
		"sample_sum    DOUBLE PRECISION NOT NULL",
		"buckets       JSONB NOT NULL DEFAULT '[]'::jsonb",
		"observed_at   TIMESTAMPTZ NOT NULL",
		`UNIQUE (build_id, metric_name, "condition")`,
		"idx_prom_histograms_lookup",
		`ON prom_histograms (metric_name, "condition", observed_at DESC)`,
	} {
		if !strings.Contains(migration006PromHistogramsSQL, want) {
			t.Errorf("006_prom_histograms.sql missing %q", want)
		}
	}
}

func TestStreamFilteringMigrationDefinesIndexAndScopedViews(t *testing.T) {
	for _, want := range []string{
		"CREATE INDEX IF NOT EXISTS idx_prow_runs_stream_started",
		"ON prow_runs (job_type, branch, started_at DESC)",
		"DROP VIEW IF EXISTS v_run_outcomes",
		"DROP VIEW IF EXISTS v_cluster_milestones",
		"DROP VIEW IF EXISTS v_phase_durations",
		"CREATE OR REPLACE VIEW v_run_outcomes",
		"CREATE OR REPLACE VIEW v_cluster_milestones",
		"CREATE OR REPLACE VIEW v_phase_durations",
		"'no_clusters'",
		"'aborted'",
		"GREATEST(EXTRACT(EPOCH FROM (phase_end - phase_start)), 0)",
	} {
		if !strings.Contains(migration007StreamFilteringSQL, want) {
			t.Errorf("007_stream_filtering.sql missing %q", want)
		}
	}

	// Every view must expose the stream columns so Grafana can scope panels.
	views := map[string]string{
		"v_run_outcomes":       viewDefinition(t, migration007StreamFilteringSQL, "v_run_outcomes"),
		"v_cluster_milestones": viewDefinition(t, migration007StreamFilteringSQL, "v_cluster_milestones"),
		"v_phase_durations":    viewDefinition(t, migration007StreamFilteringSQL, "v_phase_durations"),
	}
	for name, def := range views {
		for _, col := range []string{"r.job_type", "r.branch"} {
			if !strings.Contains(def, col) {
				t.Errorf("%s missing %q column", name, col)
			}
		}
	}

	if !strings.Contains(views["v_phase_durations"], "job_name, job_type, branch") {
		t.Errorf("v_phase_durations outer projection missing job_type/branch: %s", views["v_phase_durations"])
	}
}

// viewDefinition returns the CREATE OR REPLACE VIEW statement for name, ending
// at the next semicolon, so column assertions cannot accidentally match a
// neighbouring view.
func viewDefinition(t *testing.T, sql, name string) string {
	t.Helper()
	marker := "CREATE OR REPLACE VIEW " + name + " AS"
	start := strings.Index(sql, marker)
	if start < 0 {
		t.Fatalf("view %q not found", name)
	}
	rest := sql[start:]
	if end := strings.Index(rest, ";"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}
