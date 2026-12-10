package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/config"
	"github.com/hypershift-community/lifecycle-perf/internal/metrics"
	"github.com/hypershift-community/lifecycle-perf/internal/scraper"
	"github.com/hypershift-community/lifecycle-perf/internal/store"
)

var (
	_ store.ScrapeLocker = (*fakeScrapeLocker)(nil)
	_ scrapeRunner       = (*fakeScrapeRunner)(nil)
)

type fakeScrapeLocker struct {
	acquireErr   error
	releaseErr   error
	acquired     bool
	acquireCalls int
	releaseCalls int
	events       *[]string
}

func (f *fakeScrapeLocker) TryAcquireScrapeLock(context.Context) (func(context.Context) error, bool, error) {
	f.acquireCalls++
	if f.acquireErr != nil {
		return nil, false, f.acquireErr
	}
	if !f.acquired {
		return nil, false, nil
	}
	return func(context.Context) error {
		f.releaseCalls++
		if f.events != nil {
			*f.events = append(*f.events, "release")
		}
		return f.releaseErr
	}, true, nil
}

type fakeScrapeRunner struct {
	stats  scraper.RunStats
	err    error
	called bool
	jobs   []config.JobConfig
	events *[]string
}

func (f *fakeScrapeRunner) ScrapeJobs(_ context.Context, jobs []config.JobConfig) (scraper.RunStats, error) {
	f.called = true
	f.jobs = jobs
	if f.events != nil {
		*f.events = append(*f.events, "scrape")
	}
	return f.stats, f.err
}

func newTestLogger(t *testing.T) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func TestRunScrapeWithLockerSkipsWhenLockHeld(t *testing.T) {
	logger, logs := newTestLogger(t)
	locker := &fakeScrapeLocker{acquired: false}
	runner := &fakeScrapeRunner{}

	err := runScrapeWithLocker(context.Background(), locker, runner, nil, logger)
	if err != nil {
		t.Fatalf("expected clean exit, got %v", err)
	}
	if runner.called {
		t.Error("scrape ran while another scraper held the lock")
	}
	if locker.releaseCalls != 0 {
		t.Errorf("release called %d times on skipped run, want 0", locker.releaseCalls)
	}
	if !strings.Contains(logs.String(), "another scrape is already running; skipping") {
		t.Errorf("skip message missing from logs: %s", logs.String())
	}
}

func TestRunScrapeWithLockerRunsAndReleases(t *testing.T) {
	logger, logs := newTestLogger(t)
	var events []string
	locker := &fakeScrapeLocker{acquired: true, events: &events}
	runner := &fakeScrapeRunner{
		stats:  scraper.RunStats{Discovered: 3, Scraped: 2, Clusters: 5},
		events: &events,
	}
	jobs := []config.JobConfig{{Name: "job-a"}}

	if err := runScrapeWithLocker(context.Background(), locker, runner, jobs, logger); err != nil {
		t.Fatalf("run scrape: %v", err)
	}
	if locker.acquireCalls != 1 {
		t.Errorf("acquire called %d times, want 1", locker.acquireCalls)
	}
	if !runner.called {
		t.Error("scrape did not run while holding the lock")
	}
	if locker.releaseCalls != 1 {
		t.Errorf("release called %d times, want 1", locker.releaseCalls)
	}
	if got, want := strings.Join(events, ","), "scrape,release"; got != want {
		t.Errorf("event order = %q, want %q", got, want)
	}
	if !strings.Contains(logs.String(), "scrape finished") {
		t.Errorf("completion log missing: %s", logs.String())
	}
}

func TestRunScrapeWithLockerReleasesOnScrapeError(t *testing.T) {
	logger, _ := newTestLogger(t)
	wantErr := errors.New("gcs unavailable")
	locker := &fakeScrapeLocker{acquired: true}
	runner := &fakeScrapeRunner{err: wantErr}

	err := runScrapeWithLocker(context.Background(), locker, runner, nil, logger)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if locker.releaseCalls != 1 {
		t.Errorf("release called %d times after scrape error, want 1", locker.releaseCalls)
	}
}

func TestRunScrapeWithLockerReturnsAcquireError(t *testing.T) {
	logger, _ := newTestLogger(t)
	wantErr := errors.New("pool exhausted")
	locker := &fakeScrapeLocker{acquireErr: wantErr}
	runner := &fakeScrapeRunner{}

	err := runScrapeWithLocker(context.Background(), locker, runner, nil, logger)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if runner.called {
		t.Error("scrape ran without the lock")
	}
	if locker.releaseCalls != 0 {
		t.Errorf("release called %d times, want 0", locker.releaseCalls)
	}
}

func TestRunScrapeWithLockerLogsReleaseError(t *testing.T) {
	logger, logs := newTestLogger(t)
	releaseErr := errors.New("unlock failed")
	locker := &fakeScrapeLocker{acquired: true, releaseErr: releaseErr}
	runner := &fakeScrapeRunner{}

	if err := runScrapeWithLocker(context.Background(), locker, runner, nil, logger); err != nil {
		t.Fatalf("release failure should not fail the command: %v", err)
	}
	if !strings.Contains(logs.String(), "release scrape lock") {
		t.Errorf("release error was not logged: %s", logs.String())
	}
}

// fakeSREStore is an in-memory store.SREStore used to exercise the Prometheus
// snapshot provider without a live database.
type fakeSREStore struct {
	health    *store.HealthStatus
	healthErr error
	passRate  *store.PassRateStats
	passErr   error
	slowMode  *store.SlowModeStats
	slowErr   error
	pool      store.PoolMetrics

	variants      map[string][]store.VariantStatItem
	variantErr    error
	variantFilter []store.TrendFilter
	passFilter    store.TrendFilter
	slowThreshold float64
}

var _ store.SREStore = (*fakeSREStore)(nil)

func (f *fakeSREStore) GetHealthStatus(context.Context) (*store.HealthStatus, error) {
	return f.health, f.healthErr
}

func (f *fakeSREStore) GetPassRateStats(_ context.Context, filter store.TrendFilter) (*store.PassRateStats, error) {
	f.passFilter = filter
	return f.passRate, f.passErr
}

func (f *fakeSREStore) GetSlowModeStats(_ context.Context, filter store.TrendFilter, thresholdSec float64) (*store.SlowModeStats, error) {
	f.slowThreshold = thresholdSec
	return f.slowMode, f.slowErr
}

func (f *fakeSREStore) GetPhaseWaterfall(context.Context, store.TrendFilter) ([]store.PhaseWaterfallItem, error) {
	return nil, nil
}

func (f *fakeSREStore) GetVariantStats(_ context.Context, filter store.TrendFilter) ([]store.VariantStatItem, error) {
	f.variantFilter = append(f.variantFilter, filter)
	if f.variantErr != nil {
		return nil, f.variantErr
	}
	return f.variants[filter.Milestone], nil
}

func (f *fakeSREStore) GetTrendsWithMeta(context.Context, store.TrendFilter) (*store.TrendsResult, error) {
	return &store.TrendsResult{}, nil
}

func (f *fakeSREStore) PoolStats() store.PoolMetrics {
	return f.pool
}

func TestBuildMetricsSnapshotProvider(t *testing.T) {
	scraped := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	newest := scraped.Add(-time.Hour)
	lag := 90.5

	fake := &fakeSREStore{
		health: &store.HealthStatus{
			Healthy:            true,
			LastScrapedAt:      &scraped,
			NewestRunStartedAt: &newest,
			ScrapeLagSeconds:   &lag,
		},
		passRate: &store.PassRateStats{
			Platforms: []store.PassRateItem{
				{Platform: "aws", Total: 10, Success: 8, Failure: 1, Aborted: 1, PassRatePct: 80},
			},
		},
		slowMode: &store.SlowModeStats{
			Platforms: []store.SlowModeSummary{{Platform: "aws", Total: 4, SlowCount: 1, SlowPct: 25}},
		},
		pool: store.PoolMetrics{AcquiredConns: 2, IdleConns: 3, TotalConns: 5, MaxConns: 10},
		variants: map[string][]store.VariantStatItem{
			"InitialVersionRollout": {{Platform: "aws", Variant: "ovn", Samples: 6, P50Sec: 600, P95Sec: 900}},
			"Available":             {{Platform: "aws", Variant: "ovn", Samples: 5, P50Sec: 300, P95Sec: 400}},
			"Ready":                 {{Platform: "aws", Variant: "ovn", Samples: 4, P50Sec: 60, P95Sec: 90}},
		},
	}

	snap, err := buildMetricsSnapshotProvider(fake).Snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	if !snap.DBUp {
		t.Error("db_up = false, want true")
	}
	if !snap.LastScrapedAt.Equal(scraped) {
		t.Errorf("LastScrapedAt = %v, want %v", snap.LastScrapedAt, scraped)
	}
	if !snap.NewestRunAt.Equal(newest) {
		t.Errorf("NewestRunAt = %v, want %v", snap.NewestRunAt, newest)
	}
	if snap.ScrapeLagSec != lag {
		t.Errorf("ScrapeLagSec = %v, want %v", snap.ScrapeLagSec, lag)
	}
	if want := (metrics.PoolStats{AcquiredConns: 2, IdleConns: 3, TotalConns: 5, MaxConns: 10}); snap.Pool != want {
		t.Errorf("Pool = %+v, want %+v", snap.Pool, want)
	}
	if len(snap.Platforms) != 1 {
		t.Fatalf("Platforms = %+v, want one aws row", snap.Platforms)
	}
	if got := snap.Platforms[0]; got.Platform != "aws" || got.Success != 8 || got.PassRateRatio != 0.8 {
		t.Errorf("Platforms[0] = %+v, want aws with 8 successes and 0.8 ratio", got)
	}
	if len(snap.SlowModes) != 1 || snap.SlowModes[0].SlowRatio != 0.25 {
		t.Errorf("SlowModes = %+v, want one row with a 0.25 ratio", snap.SlowModes)
	}
	if fake.slowThreshold != store.DefaultSlowModeThresholdSec {
		t.Errorf("slow threshold = %v, want %v", fake.slowThreshold, store.DefaultSlowModeThresholdSec)
	}
	if fake.passFilter.Days != metricsWindowDays || !fake.passFilter.ExcludeFlapped || !fake.passFilter.OnlySuccess {
		t.Errorf("pass-rate filter = %+v, want the %d-day dashboard window", fake.passFilter, metricsWindowDays)
	}

	// One row per exported milestone, in the configured order.
	if len(snap.Milestones) != len(exportedMilestones) {
		t.Fatalf("Milestones = %+v, want %d rows", snap.Milestones, len(exportedMilestones))
	}
	for i, milestone := range exportedMilestones {
		got := snap.Milestones[i]
		if got.Milestone != milestone {
			t.Errorf("Milestones[%d].Milestone = %q, want %q", i, got.Milestone, milestone)
		}
		if got.Platform != "aws" || got.Variant != "ovn" {
			t.Errorf("Milestones[%d] labels = %s/%s, want aws/ovn", i, got.Platform, got.Variant)
		}
	}
	if snap.Milestones[0].P50Sec != 600 || snap.Milestones[0].Samples != 6 {
		t.Errorf("Milestones[0] = %+v, want p50 600 with 6 samples", snap.Milestones[0])
	}
}

func TestBuildMetricsSnapshotProviderDegradesWhenDBDown(t *testing.T) {
	fake := &fakeSREStore{healthErr: errors.New("ping postgres: connection refused")}

	snap, err := buildMetricsSnapshotProvider(fake).Snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot error = %v, want nil so the endpoint still renders", err)
	}
	if snap.DBUp {
		t.Error("db_up = true, want false when the health query fails")
	}
	if len(snap.Platforms) != 0 || len(snap.Milestones) != 0 {
		t.Errorf("snapshot = %+v, want empty series when the DB is unreachable", snap)
	}
}

func TestBuildMetricsSnapshotProviderSkipsFailingMilestone(t *testing.T) {
	fake := &fakeSREStore{
		health:     &store.HealthStatus{Healthy: true},
		variantErr: errors.New("query variant stats: boom"),
	}

	snap, err := buildMetricsSnapshotProvider(fake).Snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if !snap.DBUp {
		t.Error("db_up = false, want true; a failing milestone query must not poison health")
	}
	if len(snap.Milestones) != 0 {
		t.Errorf("Milestones = %+v, want none when every variant query fails", snap.Milestones)
	}
}

// TestNewMetricsHTTPServerServesOnlyMetrics pins the split listener: /metrics
// answers on the internal port, every other path 404s there, and the timeouts
// stay defensive.
func TestNewMetricsHTTPServerServesOnlyMetrics(t *testing.T) {
	provider := metrics.SnapshotProviderFunc(func(context.Context) (metrics.Snapshot, error) {
		return metrics.Snapshot{DBUp: true}, nil
	})
	srv := newMetricsHTTPServer(":9090", metrics.New(provider))

	if srv.Addr != ":9090" {
		t.Errorf("Addr = %q, want :9090", srv.Addr)
	}
	for _, tc := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"ReadHeaderTimeout", srv.ReadHeaderTimeout, 10 * time.Second},
		{"ReadTimeout", srv.ReadTimeout, 15 * time.Second},
		{"WriteTimeout", srv.WriteTimeout, 30 * time.Second},
		{"IdleTimeout", srv.IdleTimeout, 60 * time.Second},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if srv.MaxHeaderBytes != 1<<20 {
		t.Errorf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 1<<20)
	}

	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want %d", rec.Code, http.StatusOK)
	}
	if !strings.Contains(rec.Body.String(), "hcp_perf_db_up 1") {
		t.Errorf("metrics body missing hcp_perf_db_up: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /healthz on the metrics listener = %d, want %d", rec.Code, http.StatusNotFound)
	}
}
