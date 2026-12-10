package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/config"
	"github.com/hypershift-community/lifecycle-perf/internal/metrics"
	"github.com/hypershift-community/lifecycle-perf/internal/prreport"
	"github.com/hypershift-community/lifecycle-perf/internal/store"
	"github.com/jackc/pgx/v5"
)

// fakeStore is an in-memory ReadStore that records the arguments passed by the
// HTTP handlers.
type fakeStore struct {
	summary    *store.SummaryStats
	summaryErr error

	summaryFilter store.TrendFilter

	trendPoints  []store.TrendPoint
	trendBuckets []store.DailyBucket
	trendErr     error
	trendFilter  store.TrendFilter

	breakdownItems  []store.MilestoneBreakdown
	breakdownErr    error
	breakdownFilter store.TrendFilter

	runs       []store.RunRecord
	runsTotal  int
	runsErr    error
	runsFilter store.RunFilter

	detail        *store.RunDetail
	detailErr     error
	detailBuildID string

	samples               []store.OpenMetricsSample
	samplesErr            error
	samplesDays           int
	samplesExcludeFlapped bool
	samplesOnlySuccess    bool

	prSamples               []prreport.Sample
	prSamplesErr            error
	prSamplesPR             int
	prSamplesOnlySuccess    bool
	prSamplesExcludeFlapped bool
	baselines               []prreport.Baseline
	baselinesErr            error
	baselinesDays           int
	baselinesExcludePR      int
	baselinesOnlySuccess    bool
	baselinesExcludeFlapped bool

	podItems  []store.PodBreakdownItem
	podErr    error
	podFilter store.TrendFilter

	teardownStats  []store.TeardownStatsItem
	teardownPoints []store.TeardownPoint
	teardownErr    error
	teardownFilter store.TrendFilter
}

func (f *fakeStore) GetSummary(_ context.Context, filter store.TrendFilter) (*store.SummaryStats, error) {
	f.summaryFilter = filter
	return f.summary, f.summaryErr
}

func (f *fakeStore) GetTrends(_ context.Context, filter store.TrendFilter) ([]store.TrendPoint, []store.DailyBucket, error) {
	f.trendFilter = filter
	return f.trendPoints, f.trendBuckets, f.trendErr
}

func (f *fakeStore) GetBreakdown(_ context.Context, filter store.TrendFilter) ([]store.MilestoneBreakdown, error) {
	f.breakdownFilter = filter
	return f.breakdownItems, f.breakdownErr
}

func (f *fakeStore) ListRuns(_ context.Context, filter store.RunFilter) ([]store.RunRecord, int, error) {
	f.runsFilter = filter
	total := f.runsTotal
	if total == 0 {
		total = len(f.runs)
	}
	return f.runs, total, f.runsErr
}

func (f *fakeStore) GetRunDetail(_ context.Context, buildID string) (*store.RunDetail, error) {
	f.detailBuildID = buildID
	return f.detail, f.detailErr
}

func (f *fakeStore) ListOpenMetricsSamples(_ context.Context, days int, excludeFlapped, onlySuccess bool) ([]store.OpenMetricsSample, error) {
	f.samplesDays = days
	f.samplesExcludeFlapped = excludeFlapped
	f.samplesOnlySuccess = onlySuccess
	return f.samples, f.samplesErr
}

func (f *fakeStore) GetPRSamples(_ context.Context, prNumber int, onlySuccess, excludeFlapped bool) ([]prreport.Sample, error) {
	f.prSamplesPR = prNumber
	f.prSamplesOnlySuccess = onlySuccess
	f.prSamplesExcludeFlapped = excludeFlapped
	return f.prSamples, f.prSamplesErr
}

func (f *fakeStore) GetBaselineStats(_ context.Context, days int, excludePR int, onlySuccess, excludeFlapped bool) ([]prreport.Baseline, error) {
	f.baselinesDays = days
	f.baselinesExcludePR = excludePR
	f.baselinesOnlySuccess = onlySuccess
	f.baselinesExcludeFlapped = excludeFlapped
	return f.baselines, f.baselinesErr
}

func (f *fakeStore) GetPodBreakdown(_ context.Context, filter store.TrendFilter) ([]store.PodBreakdownItem, error) {
	f.podFilter = filter
	return f.podItems, f.podErr
}

func (f *fakeStore) GetTeardownStats(_ context.Context, filter store.TrendFilter) ([]store.TeardownStatsItem, []store.TeardownPoint, error) {
	f.teardownFilter = filter
	return f.teardownStats, f.teardownPoints, f.teardownErr
}

// fakePromStore layers the PromMetricsReader surface on top of fakeStore so the
// prommetrics handler can be exercised without making every ReadStore fake a
// metrics reader (the fallback path relies on that separation).
type fakePromStore struct {
	*fakeStore

	promSummary *store.PromMetricsSummary
	promErr     error
	promFilter  store.TrendFilter
}

func (f *fakePromStore) GetPromMetricsSummary(_ context.Context, filter store.TrendFilter) (*store.PromMetricsSummary, error) {
	f.promFilter = filter
	return f.promSummary, f.promErr
}

func newTestServer(t *testing.T, st ReadStore) *Server {
	t.Helper()
	return New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func doRequest(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeJSON[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode JSON %q: %v", body, err)
	}
	return v
}

func TestHealthz(t *testing.T) {
	h := newTestServer(t, &fakeStore{})
	rec := doRequest(t, h, http.MethodGet, "/healthz")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	got := decodeJSON[healthResponse](t, rec.Body.Bytes())
	if got.Status != "ok" || !got.Healthy {
		t.Fatalf(`body = %+v, want status ok and healthy true`, got)
	}
}

func TestSummary(t *testing.T) {
	tests := []struct {
		name       string
		target     string
		wantFilter store.TrendFilter
	}{
		{
			name:   "defaults",
			target: "/api/v1/summary",
			wantFilter: store.TrendFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
			},
		},
		{
			name:   "explicit overrides",
			target: "/api/v1/summary?days=7&only_success=false",
			wantFilter: store.TrendFilter{
				Days:           7,
				ExcludeFlapped: true,
				OnlySuccess:    false,
			},
		},
		{
			name:   "platform and variant forwarded",
			target: "/api/v1/summary?platform=aws&variant=ovn",
			wantFilter: store.TrendFilter{
				Platform:       "aws",
				Variant:        "ovn",
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
			},
		},
		{
			name:   "milestone and exclude_flapped forwarded",
			target: "/api/v1/summary?milestone=Available&exclude_flapped=false",
			wantFilter: store.TrendFilter{
				Milestone:      "Available",
				Days:           30,
				ExcludeFlapped: false,
				OnlySuccess:    true,
			},
		},
		{
			name:   "invalid days falls back to default",
			target: "/api/v1/summary?days=not-a-number",
			wantFilter: store.TrendFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
			},
		},
		{
			name:   "oversized days clamps to max window",
			target: "/api/v1/summary?days=99999",
			wantFilter: store.TrendFilter{
				Days:           365,
				ExcludeFlapped: true,
				OnlySuccess:    true,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStore{summary: &store.SummaryStats{TotalRuns: 3}}
			h := newTestServer(t, fake)

			rec := doRequest(t, h, http.MethodGet, tc.target)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if fake.summaryFilter != tc.wantFilter {
				t.Errorf("filter = %+v, want %+v", fake.summaryFilter, tc.wantFilter)
			}
			got := decodeJSON[store.SummaryStats](t, rec.Body.Bytes())
			if got.TotalRuns != 3 {
				t.Errorf("total_runs = %d, want 3", got.TotalRuns)
			}
		})
	}
}

func TestSummarySelectedMilestoneSerialization(t *testing.T) {
	p50, p95 := 42.5, 88.25
	fake := &fakeStore{
		summary: &store.SummaryStats{
			TotalRuns: 1,
			PlatformSummary: []store.PlatformSummaryItem{
				{
					Platform:          "aws",
					SelectedMilestone: "InitialVersionRollout",
					SelectedSamples:   7,
					P50SelectedSec:    &p50,
					P95SelectedSec:    &p95,
				},
				{
					// A platform with no samples for the selected milestone still
					// reports which milestone was queried.
					Platform:          "azure",
					SelectedMilestone: "InitialVersionRollout",
				},
			},
		},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/summary?milestone=InitialVersionRollout")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if fake.summaryFilter.Milestone != "InitialVersionRollout" {
		t.Errorf("milestone not forwarded: %+v", fake.summaryFilter)
	}

	body := decodeJSON[map[string]json.RawMessage](t, rec.Body.Bytes())

	var items []map[string]json.RawMessage
	if err := json.Unmarshal(body["platform_summary"], &items); err != nil {
		t.Fatalf("decode platform_summary: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("platform_summary len = %d, want 2", len(items))
	}

	for _, key := range []string{"selected_milestone", "selected_samples", "p50_selected_sec", "p95_selected_sec"} {
		if _, ok := items[0][key]; !ok {
			t.Errorf("platform_summary[0] missing %q", key)
		}
	}

	got := decodeJSON[store.SummaryStats](t, rec.Body.Bytes())
	first := got.PlatformSummary[0]
	if first.SelectedMilestone != "InitialVersionRollout" || first.SelectedSamples != 7 {
		t.Errorf("first = %+v, want milestone InitialVersionRollout with 7 samples", first)
	}
	if first.P50SelectedSec == nil || *first.P50SelectedSec != p50 {
		t.Errorf("p50_selected_sec = %v, want %v", first.P50SelectedSec, p50)
	}
	if first.P95SelectedSec == nil || *first.P95SelectedSec != p95 {
		t.Errorf("p95_selected_sec = %v, want %v", first.P95SelectedSec, p95)
	}

	second := got.PlatformSummary[1]
	if second.SelectedMilestone != "InitialVersionRollout" {
		t.Errorf("second milestone = %q, want InitialVersionRollout even with 0 samples", second.SelectedMilestone)
	}
	if second.SelectedSamples != 0 || second.P50SelectedSec != nil || second.P95SelectedSec != nil {
		t.Errorf("second = %+v, want zero samples and nil percentiles", second)
	}
}

func TestTrends(t *testing.T) {
	tests := []struct {
		name       string
		target     string
		wantFilter store.TrendFilter
	}{
		{
			name:   "defaults",
			target: "/api/v1/trends",
			wantFilter: store.TrendFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
			},
		},
		{
			name:   "all params forwarded",
			target: "/api/v1/trends?platform=aws&job=periodic-e2e&variant=ovn&milestone=Available&days=14&exclude_flapped=false&only_success=false",
			wantFilter: store.TrendFilter{
				Platform:       "aws",
				JobName:        "periodic-e2e",
				Variant:        "ovn",
				Milestone:      "Available",
				Days:           14,
				ExcludeFlapped: false,
				OnlySuccess:    false,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStore{
				trendPoints:  []store.TrendPoint{{BuildID: "b1"}},
				trendBuckets: []store.DailyBucket{{Day: "2026-01-01"}},
			}
			h := newTestServer(t, fake)

			rec := doRequest(t, h, http.MethodGet, tc.target)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if fake.trendFilter != tc.wantFilter {
				t.Errorf("filter = %+v, want %+v", fake.trendFilter, tc.wantFilter)
			}

			body := decodeJSON[map[string]json.RawMessage](t, rec.Body.Bytes())
			for _, key := range []string{"filter", "points", "buckets"} {
				if _, ok := body[key]; !ok {
					t.Errorf("response missing %q", key)
				}
			}
		})
	}
}

func TestBreakdown(t *testing.T) {
	fake := &fakeStore{
		breakdownItems: []store.MilestoneBreakdown{{Milestone: "Available", Samples: 2}},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/breakdown?platform=azure&job=periodic&variant=ovn&milestone=Available&days=21&exclude_flapped=false&only_success=false")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "azure",
		JobName:        "periodic",
		Variant:        "ovn",
		Milestone:      "Available",
		Days:           21,
		ExcludeFlapped: false,
		OnlySuccess:    false,
	}
	if fake.breakdownFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.breakdownFilter, want)
	}

	body := decodeJSON[map[string]json.RawMessage](t, rec.Body.Bytes())
	for _, key := range []string{"filter", "items"} {
		if _, ok := body[key]; !ok {
			t.Errorf("response missing %q", key)
		}
	}
}

func TestRuns(t *testing.T) {
	tests := []struct {
		name       string
		target     string
		wantFilter store.RunFilter
	}{
		{
			name:   "defaults",
			target: "/api/v1/runs",
			wantFilter: store.RunFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
				Limit:          50,
				Offset:         0,
			},
		},
		{
			name:   "all filters forwarded",
			target: "/api/v1/runs?platform=gcp&job=periodic-e2e&variant=ovn&release_version=4.21&days=14&only_success=false&limit=7&offset=21",
			wantFilter: store.RunFilter{
				Platform:       "gcp",
				JobName:        "periodic-e2e",
				Variant:        "ovn",
				ReleaseVersion: "4.21",
				Days:           14,
				ExcludeFlapped: true,
				OnlySuccess:    false,
				Limit:          7,
				Offset:         21,
			},
		},
		{
			name:   "invalid limit falls back to default",
			target: "/api/v1/runs?limit=0",
			wantFilter: store.RunFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
				Limit:          50,
				Offset:         0,
			},
		},
		{
			name:   "negative offset falls back to zero",
			target: "/api/v1/runs?offset=-5",
			wantFilter: store.RunFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
				Limit:          50,
				Offset:         0,
			},
		},
		{
			name:   "non-numeric offset falls back to zero",
			target: "/api/v1/runs?offset=abc",
			wantFilter: store.RunFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
				Limit:          50,
				Offset:         0,
			},
		},
		{
			name:   "exclude_flapped can be disabled",
			target: "/api/v1/runs?exclude_flapped=false",
			wantFilter: store.RunFilter{
				Days:           30,
				ExcludeFlapped: false,
				OnlySuccess:    true,
				Limit:          50,
				Offset:         0,
			},
		},
		{
			name:   "oversized limit is clamped to the store cap",
			target: "/api/v1/runs?limit=100000",
			wantFilter: store.RunFilter{
				Days:           30,
				ExcludeFlapped: true,
				OnlySuccess:    true,
				Limit:          store.MaxRunLimit,
				Offset:         0,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStore{runs: []store.RunRecord{{BuildID: "b1"}}, runsTotal: 137}
			h := newTestServer(t, fake)

			rec := doRequest(t, h, http.MethodGet, tc.target)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if fake.runsFilter != tc.wantFilter {
				t.Errorf("filter = %+v, want %+v", fake.runsFilter, tc.wantFilter)
			}

			got := decodeJSON[struct {
				Runs   []store.RunRecord `json:"runs"`
				Total  int               `json:"total"`
				Limit  int               `json:"limit"`
				Offset int               `json:"offset"`
			}](t, rec.Body.Bytes())
			if len(got.Runs) != 1 || got.Runs[0].BuildID != "b1" {
				t.Errorf("runs = %+v, want one run with build_id b1", got.Runs)
			}
			if got.Total != 137 {
				t.Errorf("total = %d, want 137", got.Total)
			}
			if got.Limit != tc.wantFilter.Limit {
				t.Errorf("limit = %d, want %d", got.Limit, tc.wantFilter.Limit)
			}
			if got.Offset != tc.wantFilter.Offset {
				t.Errorf("offset = %d, want %d", got.Offset, tc.wantFilter.Offset)
			}
		})
	}
}

func TestRunsPagination(t *testing.T) {
	fake := &fakeStore{runsTotal: 120}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/runs?limit=50&offset=50")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	want := store.RunFilter{Days: 30, ExcludeFlapped: true, OnlySuccess: true, Limit: 50, Offset: 50}
	if fake.runsFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.runsFilter, want)
	}

	got := decodeJSON[struct {
		Runs   []store.RunRecord `json:"runs"`
		Total  int               `json:"total"`
		Limit  int               `json:"limit"`
		Offset int               `json:"offset"`
	}](t, rec.Body.Bytes())
	if got.Total != 120 || got.Limit != 50 || got.Offset != 50 {
		t.Errorf("pagination = total %d, limit %d, offset %d; want 120, 50, 50", got.Total, got.Limit, got.Offset)
	}

	// An empty page must serialize as [] rather than null so clients can page
	// without a nil check, and the total still reflects every matching run.
	if !strings.Contains(rec.Body.String(), `"runs":[]`) {
		t.Errorf(`body = %s, want "runs":[]`, rec.Body.String())
	}
}

func TestRunDetail(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		fake := &fakeStore{
			detail: &store.RunDetail{Run: store.RunRecord{BuildID: "build-1"}},
		}
		h := newTestServer(t, fake)

		rec := doRequest(t, h, http.MethodGet, "/api/v1/runs/build-1")

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if fake.detailBuildID != "build-1" {
			t.Errorf("buildID = %q, want %q", fake.detailBuildID, "build-1")
		}
		got := decodeJSON[store.RunDetail](t, rec.Body.Bytes())
		if got.Run.BuildID != "build-1" {
			t.Errorf("build_id = %q, want %q", got.Run.BuildID, "build-1")
		}
	})

	t.Run("not found", func(t *testing.T) {
		fake := &fakeStore{detailErr: pgx.ErrNoRows}
		h := newTestServer(t, fake)

		rec := doRequest(t, h, http.MethodGet, "/api/v1/runs/missing")

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
		got := decodeJSON[map[string]string](t, rec.Body.Bytes())
		if got["error"] != "build not found" {
			t.Errorf("error = %q, want %q", got["error"], "build not found")
		}
	})
}

func TestOpenMetrics(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fake := &fakeStore{
		samples: []store.OpenMetricsSample{
			{
				PromMetricName:  "hypershift_hosted_cluster_transition_seconds",
				Platform:        "aws",
				JobName:         "periodic-e2e",
				Variant:         "ovn",
				ResourceKind:    "HostedCluster",
				Milestone:       "Available",
				BuildID:         "build-1",
				ClusterName:     "cluster-1",
				DurationSeconds: 12.5,
				TransitionTime:  ts,
			},
			{
				PromMetricName:  "hypershift_nodepools_transition_seconds",
				Platform:        "aws",
				JobName:         "periodic-e2e",
				Variant:         "ovn",
				ResourceKind:    "NodePool",
				Milestone:       "Ready",
				BuildID:         "build-1",
				ClusterName:     "cluster-1",
				DurationSeconds: 90,
				TransitionTime:  ts,
			},
		},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/openmetrics")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got, want := rec.Header().Get("Content-Type"), "application/openmetrics-text; version=1.0.0; charset=utf-8"; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}
	if fake.samplesDays != 30 {
		t.Errorf("days = %d, want 30", fake.samplesDays)
	}
	if !fake.samplesExcludeFlapped {
		t.Error("exclude_flapped = false, want true")
	}
	if !fake.samplesOnlySuccess {
		t.Error("only_success = false, want true")
	}

	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE hypershift_ci_lifecycle_transition_seconds gauge",
		"# TYPE hypershift_hosted_cluster_transition_seconds histogram",
		"# TYPE hypershift_nodepools_transition_seconds histogram",
		`hypershift_ci_lifecycle_transition_seconds{source_metric="hypershift_hosted_cluster_transition_seconds"`,
		"# EOF\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
	if !strings.HasSuffix(body, "# EOF\n") {
		t.Error("body does not end with # EOF")
	}
}

func TestOpenMetricsQueryOverrides(t *testing.T) {
	fake := &fakeStore{}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/openmetrics?days=5&exclude_flapped=false&only_success=false")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if fake.samplesDays != 5 {
		t.Errorf("days = %d, want 5", fake.samplesDays)
	}
	if fake.samplesExcludeFlapped {
		t.Error("exclude_flapped = true, want false")
	}
	if fake.samplesOnlySuccess {
		t.Error("only_success = true, want false")
	}
}

func TestServesIndexHTML(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	rec := doRequest(t, h, http.MethodGet, "/")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !strings.Contains(rec.Body.String(), "HyperShift Lifecycle Performance") {
		t.Error("body does not contain the index page title")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-cache")
	}
}

// TestIndexHTMLHasExtendedWindowOptions guards the window selector so the longer
// reporting windows stay offered alongside the original 1-90 day choices.
func TestIndexHTMLHasExtendedWindowOptions(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	rec := doRequest(t, h, http.MethodGet, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()

	for _, want := range []string{
		`<option value="30" selected>Last 30 days</option>`,
		`<option value="90">Last 90 days</option>`,
		`<option value="180">Last 180 days</option>`,
		`<option value="365">Last 365 days</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %q", want)
		}
	}

	// Ordering matters for the dropdown: the long windows follow the 90 day
	// entry and must close out the select element.
	idx90 := strings.Index(body, `<option value="90">Last 90 days</option>`)
	idx180 := strings.Index(body, `<option value="180">Last 180 days</option>`)
	idx365 := strings.Index(body, `<option value="365">Last 365 days</option>`)
	if idx90 < 0 || idx90 >= idx180 || idx180 >= idx365 {
		t.Errorf("window options out of order: 90=%d 180=%d 365=%d", idx90, idx180, idx365)
	}
}

func TestIndexHTMLHasSourceJobsStrip(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	rec := doRequest(t, h, http.MethodGet, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()

	// The strip container sits between the filters and KPI cards and starts
	// hidden so the fallback stream jobs can paint it without layout shift.
	for _, want := range []string{
		`<section class="source-jobs" id="sourceJobs" aria-label="Scraped Prow jobs" hidden></section>`,
		`.source-jobs`,
		`.source-job-pill.active`,
		`class="source-job-filter"`,
		`class="source-job-link"`,
		`title="Open Prow job history"`,
		`function renderSourceJobs(stream)`,
		`function syncSourceJobsActive()`,
		`renderSourceJobs(stream)`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
}

func TestStreamsEndpoint(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	rec := doRequest(t, h, http.MethodGet, "/api/v1/streams")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	got := decodeJSON[struct {
		Streams []config.Stream `json:"streams"`
	}](t, rec.Body.Bytes())
	if len(got.Streams) != 7 {
		t.Fatalf("streams = %+v, want main plus six periodic streams", got.Streams)
	}

	v2Platforms := map[string]string{
		"aws":      "e2e-v2-aws",
		"azure":    "e2e-v2-azure-self-managed",
		"gcp":      "e2e-v2-gke",
		"kubevirt": "e2e-kubevirt-aws-ovn-csi",
	}
	legacyPlatforms := map[string]string{
		"aws":      "e2e-aws-ovn",
		"azure":    "e2e-aks",
		"kubevirt": "e2e-kubevirt-aws-ovn-csi",
	}
	legacy422Platforms := map[string]string{
		"aws":      "e2e-v2-aws",
		"azure":    "e2e-aks",
		"kubevirt": "e2e-kubevirt-aws-ovn-csi",
	}

	want := []struct {
		slug      string
		path      string
		jobType   string
		branch    string
		version   string
		platforms map[string]string
	}{
		{"main-presubmits", "/", "presubmit", "main", "", map[string]string{
			"aws":      "e2e-v2-aws",
			"azure":    "e2e-v2-azure-self-managed",
			"gcp":      "e2e-v2-gke",
			"kubevirt": "e2e-kubevirt-aws-ovn-reduced",
		}},
		{"periodic-5.2", "/periodics/5.2", "periodic", "release-5.2", "5.2", v2Platforms},
		{"periodic-5.1", "/periodics/5.1", "periodic", "release-5.1", "5.1", v2Platforms},
		{"periodic-5.0", "/periodics/5.0", "periodic", "release-5.0", "5.0", v2Platforms},
		{"periodic-4.22", "/periodics/4.22", "periodic", "release-4.22", "4.22", legacy422Platforms},
		{"periodic-4.21", "/periodics/4.21", "periodic", "release-4.21", "4.21", legacyPlatforms},
		{"periodic-4.20", "/periodics/4.20", "periodic", "release-4.20", "4.20", legacyPlatforms},
	}

	const historyBase = "https://prow.ci.openshift.org/job-history/gs/test-platform-results"
	for i, w := range want {
		stream := got.Streams[i]
		if stream.Slug != w.slug || stream.Path != w.path || stream.JobType != w.jobType ||
			stream.Branch != w.branch || stream.Version != w.version {
			t.Errorf("stream[%d] = %+v, want slug %q path %q branch %q", i, stream, w.slug, w.path, w.branch)
		}
		if len(stream.Platforms) != len(w.platforms) {
			t.Errorf("%s platforms = %v, want %v", w.slug, stream.Platforms, w.platforms)
		}
		for platform, target := range w.platforms {
			if got := stream.Platforms[platform]; got != target {
				t.Errorf("%s %s target = %q, want %q", w.slug, platform, got, target)
			}
		}

		dir := "pr-logs/directory"
		if w.jobType == "periodic" {
			dir = "logs"
		}
		if len(stream.Jobs) != len(w.platforms) {
			t.Fatalf("%s jobs = %+v, want one per platform", w.slug, stream.Jobs)
		}
		for j, job := range stream.Jobs {
			if wantURL := historyBase + "/" + dir + "/" + job.Name; job.HistoryURL != wantURL {
				t.Errorf("%s job[%d] history_url = %q, want %q", w.slug, j, job.HistoryURL, wantURL)
			}
			if target := w.platforms[job.Platform]; target != job.Target {
				t.Errorf("%s job[%d] platform/target = %q/%q, want target %q", w.slug, j, job.Platform, job.Target, target)
			}
			if job.Layout == "" {
				t.Errorf("%s job[%d] has an empty layout", w.slug, j)
			}
		}
	}

	main := got.Streams[0]
	if main.Label != "Main Presubmits" || main.Title != "Main Presubmits (main)" {
		t.Errorf("main stream labels = %q / %q", main.Label, main.Title)
	}
	if got := got.Streams[1].Platforms["kubevirt"]; got != "e2e-kubevirt-aws-ovn-csi" {
		t.Errorf("5.2 kubevirt target = %q, want e2e-kubevirt-aws-ovn-csi", got)
	}

	// The retired 4.x streams carry three platforms each and never advertise GCP.
	for _, slug := range []string{"periodic-4.22", "periodic-4.21", "periodic-4.20"} {
		stream := got.Streams[0]
		for _, candidate := range got.Streams {
			if candidate.Slug == slug {
				stream = candidate
				break
			}
		}
		if stream.Slug != slug {
			t.Fatalf("missing stream %q", slug)
		}
		if len(stream.Jobs) != 3 {
			t.Errorf("%s jobs = %+v, want 3", slug, stream.Jobs)
		}
		if _, ok := stream.Platforms["gcp"]; ok {
			t.Errorf("%s platforms = %v, must not include gcp", slug, stream.Platforms)
		}
	}
}

func TestStreamsEndpointWithJobs(t *testing.T) {
	jobs := []config.JobConfig{
		{Name: "periodic-4.19-aws", Platform: "aws", Target: "e2e-v2-aws", JobType: "periodic", Branch: "release-4.19"},
	}
	h := New(&fakeStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)), WithJobs(jobs))

	rec := doRequest(t, h, http.MethodGet, "/api/v1/streams")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	got := decodeJSON[struct {
		Streams []config.Stream `json:"streams"`
	}](t, rec.Body.Bytes())
	if len(got.Streams) != 1 || got.Streams[0].Slug != "periodic-4.19" {
		t.Fatalf("streams = %+v, want only periodic-4.19", got.Streams)
	}
	streamJobs := got.Streams[0].Jobs
	if len(streamJobs) != 1 || streamJobs[0].Name != "periodic-4.19-aws" ||
		streamJobs[0].HistoryURL != "https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-4.19-aws" {
		t.Errorf("stream jobs = %+v, want the periodic-4.19-aws history entry", streamJobs)
	}
}

func TestStreamFilterForwardedAcrossEndpoints(t *testing.T) {
	const query = "?job_type=periodic&branch=release-5.2"

	tests := []struct {
		name       string
		target     string
		wantFilter store.TrendFilter
		recorded   func(*fakeStore) store.TrendFilter
	}{
		{"summary", "/api/v1/summary" + query, store.TrendFilter{Days: 30, ExcludeFlapped: true, OnlySuccess: true}, func(f *fakeStore) store.TrendFilter { return f.summaryFilter }},
		{"trends", "/api/v1/trends" + query, store.TrendFilter{Days: 30, ExcludeFlapped: true, OnlySuccess: true}, func(f *fakeStore) store.TrendFilter { return f.trendFilter }},
		{"breakdown", "/api/v1/breakdown" + query, store.TrendFilter{Days: 30, ExcludeFlapped: true, OnlySuccess: true}, func(f *fakeStore) store.TrendFilter { return f.breakdownFilter }},
		{"pod breakdown", "/api/v1/pods/breakdown" + query, store.TrendFilter{Days: 30, ExcludeFlapped: true, OnlySuccess: true}, func(f *fakeStore) store.TrendFilter { return f.podFilter }},
		{"teardown", "/api/v1/teardown" + query, store.TrendFilter{Days: 30, ExcludeFlapped: true, OnlySuccess: true}, func(f *fakeStore) store.TrendFilter { return f.teardownFilter }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStore{}
			h := newTestServer(t, fake)
			rec := doRequest(t, h, http.MethodGet, tc.target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			got := tc.recorded(fake)
			if got.JobType != "periodic" || got.Branch != "release-5.2" {
				t.Errorf("forwarded job_type/branch = %q/%q, want periodic/release-5.2", got.JobType, got.Branch)
			}
			got.JobType, got.Branch = "", ""
			if got != tc.wantFilter {
				t.Errorf("remaining filter = %+v, want %+v", got, tc.wantFilter)
			}
		})
	}

	t.Run("runs", func(t *testing.T) {
		fake := &fakeStore{}
		h := newTestServer(t, fake)
		rec := doRequest(t, h, http.MethodGet, "/api/v1/runs"+query)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if fake.runsFilter.JobType != "periodic" || fake.runsFilter.Branch != "release-5.2" {
			t.Errorf("runs filter = %+v, want periodic/release-5.2", fake.runsFilter)
		}
	})
}

func TestStreamRoutes(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	for _, target := range []string{"/presubmits/main", "/periodics/5.2", "/periodics/5.1", "/periodics/5.0", "/periodics/4.22", "/periodics/4.21", "/periodics/4.20"} {
		t.Run(target, func(t *testing.T) {
			rec := doRequest(t, h, http.MethodGet, target)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
				t.Errorf("Cache-Control = %q, want no-cache", got)
			}
			if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Errorf("Content-Type = %q, want text/html; charset=utf-8", got)
			}
			if !strings.Contains(rec.Body.String(), "HyperShift Lifecycle Performance") {
				t.Error("body does not contain the index page title")
			}
		})
	}

	rec := doRequest(t, h, http.MethodGet, "/periodics/9.9")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	got := decodeJSON[map[string]string](t, rec.Body.Bytes())
	if got["error"] == "" {
		t.Errorf("body = %v, want an error message", got)
	}
}

func TestPeriodicRouteUsesConfiguredStreams(t *testing.T) {
	jobs := []config.JobConfig{
		{Name: "p-419-aws", Platform: "aws", Target: "e2e-v2-aws", JobType: "periodic", Branch: "release-4.19"},
	}
	h := New(&fakeStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)), WithJobs(jobs))

	if rec := doRequest(t, h, http.MethodGet, "/periodics/4.19"); rec.Code != http.StatusOK {
		t.Errorf("/periodics/4.19 status = %d, want 200", rec.Code)
	}
	if rec := doRequest(t, h, http.MethodGet, "/periodics/5.2"); rec.Code != http.StatusNotFound {
		t.Errorf("/periodics/5.2 status = %d, want 404 with only 4.19 configured", rec.Code)
	}
}

// TestIndexHTMLGlossaryWiring guards the inline info-icon wiring: every icon
// must reference a key that exists in the GLOSSARY definition, so a renamed or
// removed term never leaves a dangling tooltip.
func TestIndexHTMLGlossaryWiring(t *testing.T) {
	h := newTestServer(t, &fakeStore{})
	rec := doRequest(t, h, http.MethodGet, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()

	for _, want := range []string{
		`id="glossaryBtn"`, `id="glossaryModal"`, `id="infoPopover"`, "DEFAULT_PAGE_SIZE = 10",
		`id="promMetricsPanel"`, "/api/v1/prommetrics",
		`<option value="gcp">GCP (e2e-v2-gke)</option>`,
		`<option value="azure">Azure (e2e-v2-azure-self-managed)</option>`,
		`<option value="kubevirt">KubeVirt (e2e-kubevirt-aws-ovn-reduced)</option>`,
		`.badge-gcp`, `.badge-kubevirt`,
		`const PLATFORM_ORDER = ['aws', 'azure', 'gcp', 'kubevirt']`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index page is missing %q", want)
		}
	}

	// Isolate the GLOSSARY object so the test tracks the single source of truth.
	const glossaryStart = "const GLOSSARY = {"
	start := strings.Index(body, glossaryStart)
	if start == -1 {
		t.Fatal("index page is missing the GLOSSARY definition")
	}
	rest := body[start:]
	end := strings.Index(rest, "const GLOSSARY_INDEX")
	if end == -1 {
		t.Fatal("could not locate the end of the GLOSSARY definition")
	}

	// Term entries are indented eight spaces inside their category object.
	termKeyRe := regexp.MustCompile(`(?m)^        ([A-Za-z0-9_]+): \{`)
	keys := map[string]bool{}
	for _, m := range termKeyRe.FindAllStringSubmatch(rest[:end], -1) {
		keys[m[1]] = true
	}
	if len(keys) < 10 {
		t.Fatalf("parsed only %d GLOSSARY keys, want at least 10: %v", len(keys), keys)
	}

	dataGlossaryRe := regexp.MustCompile(`data-glossary="([A-Za-z0-9_]+)"`)
	infoIconRe := regexp.MustCompile(`infoIcon\(\s*['"]([A-Za-z0-9_]+)['"]\s*\)`)

	refs := map[string]int{}
	for _, m := range dataGlossaryRe.FindAllStringSubmatch(body, -1) {
		refs[m[1]]++
	}
	for _, m := range infoIconRe.FindAllStringSubmatch(body, -1) {
		refs[m[1]]++
	}

	wired := 0
	for key, n := range refs {
		wired += n
		if !keys[key] {
			t.Errorf("info icon references undefined glossary key %q", key)
		}
	}
	if wired < 10 {
		t.Errorf("wired %d info icons, want at least 10", wired)
	}
}

// TestIndexHTMLStandardPlatformColors locks in the four standard platform hues
// as the single colour identity for every chart: it checks the PLATFORM_STYLE
// RGB triples, that the shared platformRGBA/platformPattern helpers exist, and
// that no foreign hue (the old data-plane teal/lime/pink or semantic
// green/red/amber outcome fills) creeps back into the charting code.
func TestIndexHTMLStandardPlatformColors(t *testing.T) {
	h := newTestServer(t, &fakeStore{})
	rec := doRequest(t, h, http.MethodGet, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()

	for _, want := range []string{
		// Single source of truth: the four standard RGB triples.
		"aws: { label: 'AWS', hex: '#ff9900', rgb: [255, 153, 0] }",
		"azure: { label: 'Azure', hex: '#38bdf8', rgb: [56, 189, 248] }",
		"gcp: { label: 'GCP', hex: '#34d399', rgb: [52, 211, 153] }",
		"kubevirt: { label: 'KubeVirt', hex: '#a78bfa', rgb: [167, 139, 250] }",
		// Shared helpers used by every chart.
		"function platformRGBA(platform, alpha)",
		"function platformPattern(platform, kind, alpha)",
		"ctx.createPattern(tileCanvas, 'repeat')",
		"const platformPatternCache = new Map()",
		// Pass-rate chart: fill style + border in the platform's own colour.
		"function outcomeFill(platform, outcome)",
		"function outcomeBorder(platform, outcome)",
		"platformPattern(platform, 'stripe', 0.90)",
		"platformPattern(platform, 'dots', 0.80)",
		"solid = Success, striped = Failure, dotted = Aborted, outlined = No clusters",
		// Phase waterfall: stepped solid control-plane vs striped data-plane.
		"const PHASE_CONTROL_ALPHAS = [0.92, 0.76, 0.60, 0.45]",
		"const PHASE_DATA_ALPHAS = [0.90, 0.65, 0.48, 0.35]",
		"solid shades = control plane, diagonal stripes = data plane",
		// The five remaining charts must keep resolving colour through PLATFORM_STYLE.
		"platformChartColor(key, 'hex')",
		"platformChartColor(key, 'band')",
		"platformChartColor(key, 'p95')",
		"platformChartColor(key, 'scatter')",
		"backgroundColor: platformChartColor(platform, 'solid')",
		"backgroundColor: platformChartColor(platform, 'faint')",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index page is missing %q", want)
		}
	}

	for _, banned := range []string{
		// Obsolete outcome palette and per-platform opacity hacks.
		"OUTCOME_ALPHAS",
		"platformOutcomeAlpha",
		"outcomeColor(",
		"rgba(34,197,94,ALPHA)",
		"rgba(239,68,68,ALPHA)",
		"rgba(245,158,11,ALPHA)",
		// Foreign data-plane hues (teal / lime / pink) and the old palette table.
		"PHASE_PALETTE",
		"rgba(20,184,166",
		"rgba(163,230,53",
		"rgba(244,114,182",
	} {
		if strings.Contains(body, banned) {
			t.Errorf("index page still contains obsolete/foreign colour usage %q", banned)
		}
	}

	// The four platform badges must not introduce a fifth platform hue.
	for _, hue := range []string{"#ff9900", "#38bdf8", "#34d399", "#a78bfa"} {
		if n := strings.Count(body, hue); n < 2 {
			t.Errorf("hex %s appears %d times, want at least 2 (CSS var + PLATFORM_STYLE)", hue, n)
		}
	}
}

// newPRReportStore returns a fake primed with one regressing and one improving
// milestone so the built report exercises comparisons and the verdict.
func newPRReportStore() *fakeStore {
	return &fakeStore{
		prSamples: []prreport.Sample{
			{Platform: "aws", Variant: "public", Milestone: "Available", BuildID: "b1", DurationSec: 300, SpyglassURL: "https://spyglass/b1"},
			{Platform: "aws", Variant: "public", Milestone: "Ready", BuildID: "b1", DurationSec: 30, SpyglassURL: "https://spyglass/b1"},
		},
		baselines: []prreport.Baseline{
			{Platform: "aws", Variant: "public", Milestone: "Available", Samples: 10, P50Sec: 60, P95Sec: 90},
			{Platform: "aws", Variant: "public", Milestone: "Ready", Samples: 10, P50Sec: 60, P95Sec: 90},
		},
	}
}

func TestPRReportJSON(t *testing.T) {
	fake := newPRReportStore()
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/pr/10395/report")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got, want := rec.Header().Get("Content-Type"), "application/json; charset=utf-8"; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}
	if fake.prSamplesPR != 10395 {
		t.Errorf("GetPRSamples pr = %d, want 10395", fake.prSamplesPR)
	}
	if !fake.prSamplesOnlySuccess || !fake.prSamplesExcludeFlapped {
		t.Errorf("GetPRSamples flags = (onlySuccess=%t, excludeFlapped=%t), want both true",
			fake.prSamplesOnlySuccess, fake.prSamplesExcludeFlapped)
	}
	if fake.baselinesDays != 30 {
		t.Errorf("GetBaselineStats days = %d, want 30", fake.baselinesDays)
	}
	if fake.baselinesExcludePR != 10395 {
		t.Errorf("GetBaselineStats excludePR = %d, want 10395", fake.baselinesExcludePR)
	}
	if !fake.baselinesOnlySuccess || !fake.baselinesExcludeFlapped {
		t.Errorf("GetBaselineStats flags = (onlySuccess=%t, excludeFlapped=%t), want both true",
			fake.baselinesOnlySuccess, fake.baselinesExcludeFlapped)
	}

	got := decodeJSON[struct {
		PRNumber         int                   `json:"pr_number"`
		BaselineDays     int                   `json:"baseline_days"`
		Verdict          string                `json:"verdict"`
		RegressionCount  int                   `json:"regression_count"`
		ImprovementCount int                   `json:"improvement_count"`
		Comparisons      []prreport.Comparison `json:"comparisons"`
		Markdown         string                `json:"markdown"`
	}](t, rec.Body.Bytes())

	if got.PRNumber != 10395 {
		t.Errorf("pr_number = %d, want 10395", got.PRNumber)
	}
	if got.BaselineDays != 30 {
		t.Errorf("baseline_days = %d, want 30", got.BaselineDays)
	}
	if got.Verdict != "regression" {
		t.Errorf("verdict = %q, want %q", got.Verdict, "regression")
	}
	if got.RegressionCount != 1 || got.ImprovementCount != 1 {
		t.Errorf("regressions/improvements = %d/%d, want 1/1", got.RegressionCount, got.ImprovementCount)
	}
	if len(got.Comparisons) != 2 {
		t.Fatalf("comparisons = %d, want 2", len(got.Comparisons))
	}
	statuses := map[prreport.Status]bool{}
	for _, c := range got.Comparisons {
		statuses[c.Status] = true
	}
	if !statuses[prreport.StatusRegression] || !statuses[prreport.StatusImprovement] {
		t.Errorf("comparison statuses = %v, want a regression and an improvement", got.Comparisons)
	}
	if !strings.Contains(got.Markdown, "## PR #10395 Performance Report") {
		t.Errorf("markdown missing report heading: %q", got.Markdown)
	}
	if !strings.Contains(got.Markdown, "| Platform | Variant | Milestone |") {
		t.Errorf("markdown missing table header: %q", got.Markdown)
	}
}

func TestPRReportMarkdown(t *testing.T) {
	for _, format := range []string{"markdown", "md"} {
		t.Run(format, func(t *testing.T) {
			h := newTestServer(t, newPRReportStore())

			rec := doRequest(t, h, http.MethodGet, "/api/v1/pr/10395/report?format="+format)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got, want := rec.Header().Get("Content-Type"), "text/markdown; charset=utf-8"; got != want {
				t.Errorf("Content-Type = %q, want %q", got, want)
			}
			body := rec.Body.String()
			for _, want := range []string{
				"## PR #10395 Performance Report",
				"| Platform | Variant | Milestone |",
				"| aws | public | Available |",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("body missing %q:\n%s", want, body)
				}
			}
		})
	}
}

func TestPRReportForwardsFilter(t *testing.T) {
	fake := newPRReportStore()
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/pr/7/report?days=14&only_success=false&exclude_flapped=false")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if fake.prSamplesPR != 7 || fake.baselinesExcludePR != 7 {
		t.Errorf("pr = (%d, %d), want both 7", fake.prSamplesPR, fake.baselinesExcludePR)
	}
	if fake.baselinesDays != 14 {
		t.Errorf("days = %d, want 14", fake.baselinesDays)
	}
	if fake.prSamplesOnlySuccess || fake.prSamplesExcludeFlapped {
		t.Errorf("GetPRSamples flags = (onlySuccess=%t, excludeFlapped=%t), want both false",
			fake.prSamplesOnlySuccess, fake.prSamplesExcludeFlapped)
	}
	if fake.baselinesOnlySuccess || fake.baselinesExcludeFlapped {
		t.Errorf("GetBaselineStats flags = (onlySuccess=%t, excludeFlapped=%t), want both false",
			fake.baselinesOnlySuccess, fake.baselinesExcludeFlapped)
	}
}

func TestPRReportInvalidNumber(t *testing.T) {
	tests := []string{
		"/api/v1/pr/abc/report",
		"/api/v1/pr/0/report",
		"/api/v1/pr/-4/report",
	}
	for _, target := range tests {
		t.Run(target, func(t *testing.T) {
			fake := newPRReportStore()
			h := newTestServer(t, fake)

			rec := doRequest(t, h, http.MethodGet, target)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
			got := decodeJSON[map[string]string](t, rec.Body.Bytes())
			if got["error"] == "" {
				t.Errorf("body = %v, want an error message", got)
			}
			if fake.prSamplesPR != 0 || fake.baselinesDays != 0 {
				t.Errorf("store was queried for an invalid PR: samplesPR=%d baselinesDays=%d",
					fake.prSamplesPR, fake.baselinesDays)
			}
		})
	}
}

func TestPodBreakdown(t *testing.T) {
	fake := &fakeStore{
		podItems: []store.PodBreakdownItem{{Platform: "aws", Component: "kube-apiserver", Samples: 2}},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/pods/breakdown?platform=aws&variant=public&days=14&only_success=true")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "aws",
		Variant:        "public",
		Days:           14,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	if fake.podFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.podFilter, want)
	}

	got := decodeJSON[struct {
		Filter store.TrendFilter        `json:"filter"`
		Items  []store.PodBreakdownItem `json:"items"`
	}](t, rec.Body.Bytes())
	if got.Filter != want {
		t.Errorf("echoed filter = %+v, want %+v", got.Filter, want)
	}
	if len(got.Items) != 1 || got.Items[0].Component != "kube-apiserver" {
		t.Errorf("items = %+v, want one kube-apiserver item", got.Items)
	}
}

func TestPodBreakdownEmptyEncodesArray(t *testing.T) {
	fake := &fakeStore{ /* podItems left nil */ }
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/pods/breakdown")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"items":[]`) {
		t.Errorf("body = %s, want \"items\":[]", body)
	}
}

func TestTeardown(t *testing.T) {
	p50 := 120.5
	fake := &fakeStore{
		teardownStats: []store.TeardownStatsItem{{
			Platform:        "azure",
			Variant:         "all",
			Samples:         3,
			SucceededCount:  3,
			P50HCDestroySec: &p50,
		}},
		teardownPoints: []store.TeardownPoint{{
			BuildID:     "b1",
			Platform:    "azure",
			Variant:     "all",
			ClusterName: "cluster-1",
			Succeeded:   true,
		}},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/teardown?platform=azure&variant=all&days=30&only_success=true")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "azure",
		Variant:        "all",
		Days:           30,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	if fake.teardownFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.teardownFilter, want)
	}

	got := decodeJSON[struct {
		Filter store.TrendFilter         `json:"filter"`
		Stats  []store.TeardownStatsItem `json:"stats"`
		Points []store.TeardownPoint     `json:"points"`
	}](t, rec.Body.Bytes())
	if got.Filter != want {
		t.Errorf("echoed filter = %+v, want %+v", got.Filter, want)
	}
	if len(got.Stats) != 1 || got.Stats[0].Samples != 3 {
		t.Errorf("stats = %+v, want one item with 3 samples", got.Stats)
	}
	if len(got.Points) != 1 || got.Points[0].BuildID != "b1" {
		t.Errorf("points = %+v, want one point for b1", got.Points)
	}
}

func TestTeardownEmptyEncodesArrays(t *testing.T) {
	fake := &fakeStore{ /* stats and points left nil */ }
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/teardown")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	for _, want := range []string{`"stats":[]`, `"points":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("body = %s, want %s", body, want)
		}
	}
}

func TestNewEndpointsStoreErrors(t *testing.T) {
	storeErr := errors.New("boom")
	tests := []struct {
		name   string
		target string
		fake   *fakeStore
	}{
		{
			name:   "pr report samples",
			target: "/api/v1/pr/10395/report",
			fake:   &fakeStore{prSamplesErr: storeErr},
		},
		{
			name:   "pr report baselines",
			target: "/api/v1/pr/10395/report",
			fake:   &fakeStore{baselinesErr: storeErr},
		},
		{
			name:   "pod breakdown",
			target: "/api/v1/pods/breakdown",
			fake:   &fakeStore{podErr: storeErr},
		},
		{
			name:   "teardown",
			target: "/api/v1/teardown",
			fake:   &fakeStore{teardownErr: storeErr},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestServer(t, tc.fake)

			rec := doRequest(t, h, http.MethodGet, tc.target)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
			}
			got := decodeJSON[map[string]string](t, rec.Body.Bytes())
			if got["error"] != "internal server error" {
				t.Errorf("error = %q, want %q", got["error"], "internal server error")
			}
			if strings.Contains(rec.Body.String(), storeErr.Error()) {
				t.Errorf("body leaked the internal error: %s", rec.Body.String())
			}
		})
	}
}

// fakeSREStore layers the observability surface on top of fakeStore so a single
// test server can exercise both the basic and the SRE endpoints.
type fakeSREStore struct {
	*fakeStore

	health    *store.HealthStatus
	healthErr error

	passRate       *store.PassRateStats
	passRateErr    error
	passRateFilter store.TrendFilter

	slowMode          *store.SlowModeStats
	slowModeErr       error
	slowModeFilter    store.TrendFilter
	slowModeThreshold float64

	phases       []store.PhaseWaterfallItem
	phasesErr    error
	phasesFilter store.TrendFilter

	variants       []store.VariantStatItem
	variantsErr    error
	variantsFilter store.TrendFilter

	trendsResult *store.TrendsResult
	trendsErr    error
	trendsFilter store.TrendFilter

	pool store.PoolMetrics
}

func newFakeSRE() *fakeSREStore {
	return &fakeSREStore{fakeStore: &fakeStore{}}
}

func (f *fakeSREStore) GetHealthStatus(context.Context) (*store.HealthStatus, error) {
	return f.health, f.healthErr
}

func (f *fakeSREStore) GetPassRateStats(_ context.Context, filter store.TrendFilter) (*store.PassRateStats, error) {
	f.passRateFilter = filter
	return f.passRate, f.passRateErr
}

func (f *fakeSREStore) GetSlowModeStats(_ context.Context, filter store.TrendFilter, thresholdSec float64) (*store.SlowModeStats, error) {
	f.slowModeFilter = filter
	f.slowModeThreshold = thresholdSec
	return f.slowMode, f.slowModeErr
}

func (f *fakeSREStore) GetPhaseWaterfall(_ context.Context, filter store.TrendFilter) ([]store.PhaseWaterfallItem, error) {
	f.phasesFilter = filter
	return f.phases, f.phasesErr
}

func (f *fakeSREStore) GetVariantStats(_ context.Context, filter store.TrendFilter) ([]store.VariantStatItem, error) {
	f.variantsFilter = filter
	return f.variants, f.variantsErr
}

func (f *fakeSREStore) GetTrendsWithMeta(_ context.Context, filter store.TrendFilter) (*store.TrendsResult, error) {
	f.trendsFilter = filter
	return f.trendsResult, f.trendsErr
}

func (f *fakeSREStore) PoolStats() store.PoolMetrics {
	return f.pool
}

func TestHealthzSRE(t *testing.T) {
	scraped := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	lag := 45.5

	t.Run("healthy", func(t *testing.T) {
		fake := newFakeSRE()
		fake.health = &store.HealthStatus{
			Healthy:          true,
			LastScrapedAt:    &scraped,
			ScrapeLagSeconds: &lag,
			TotalRuns:        12,
		}
		h := newTestServer(t, fake)

		rec := doRequest(t, h, http.MethodGet, "/healthz")

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		got := decodeJSON[healthResponse](t, rec.Body.Bytes())
		if got.Status != "ok" || !got.Healthy {
			t.Errorf("status/healthy = %q/%v, want ok/true", got.Status, got.Healthy)
		}
		if got.TotalRuns != 12 {
			t.Errorf("total_runs = %d, want 12", got.TotalRuns)
		}
		if got.LastScrapedAt == nil || !got.LastScrapedAt.Equal(scraped) {
			t.Errorf("last_scraped_at = %v, want %v", got.LastScrapedAt, scraped)
		}
	})

	t.Run("store reports unhealthy", func(t *testing.T) {
		fake := newFakeSRE()
		fake.health = &store.HealthStatus{Healthy: false}
		h := newTestServer(t, fake)

		rec := doRequest(t, h, http.MethodGet, "/healthz")

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		got := decodeJSON[healthResponse](t, rec.Body.Bytes())
		if got.Status != "degraded" || got.Healthy {
			t.Errorf("status/healthy = %q/%v, want degraded/false", got.Status, got.Healthy)
		}
	})

	t.Run("health query fails", func(t *testing.T) {
		fake := newFakeSRE()
		fake.healthErr = errors.New("dial tcp 10.0.0.1:5432: connection refused")
		h := newTestServer(t, fake)

		rec := doRequest(t, h, http.MethodGet, "/healthz")

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if strings.Contains(rec.Body.String(), "dial tcp") {
			t.Errorf("body leaked the internal error: %s", rec.Body.String())
		}
		got := decodeJSON[healthResponse](t, rec.Body.Bytes())
		if got.Status != "degraded" || got.Healthy {
			t.Errorf("status/healthy = %q/%v, want degraded/false", got.Status, got.Healthy)
		}
	})
}

func TestReadyz(t *testing.T) {
	t.Run("healthy", func(t *testing.T) {
		fake := newFakeSRE()
		fake.health = &store.HealthStatus{Healthy: true, TotalRuns: 4}
		h := newTestServer(t, fake)

		rec := doRequest(t, h, http.MethodGet, "/readyz")

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		got := decodeJSON[healthResponse](t, rec.Body.Bytes())
		if got.Status != "ok" || !got.Healthy {
			t.Errorf("status/healthy = %q/%v, want ok/true", got.Status, got.Healthy)
		}
	})

	t.Run("db unreachable returns 503", func(t *testing.T) {
		fake := newFakeSRE()
		fake.healthErr = errors.New("ping postgres: no route to host")
		h := newTestServer(t, fake)

		rec := doRequest(t, h, http.MethodGet, "/readyz")

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
		}
		got := decodeJSON[healthResponse](t, rec.Body.Bytes())
		if got.Status != "degraded" {
			t.Errorf("status = %q, want degraded", got.Status)
		}
		if strings.Contains(rec.Body.String(), "no route to host") {
			t.Errorf("body leaked the internal error: %s", rec.Body.String())
		}
	})

	t.Run("no SRE store stays ready", func(t *testing.T) {
		h := newTestServer(t, &fakeStore{})

		rec := doRequest(t, h, http.MethodGet, "/readyz")

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		got := decodeJSON[healthResponse](t, rec.Body.Bytes())
		if got.Status != "ok" || !got.Healthy {
			t.Errorf("status/healthy = %q/%v, want ok/true", got.Status, got.Healthy)
		}
	})
}

func TestTrendsWithMeta(t *testing.T) {
	fake := newFakeSRE()
	fake.trendsResult = &store.TrendsResult{
		Points:         []store.TrendPoint{{BuildID: "b1"}},
		Daily:          []store.DailyBucket{{Day: "2026-01-01"}},
		Total:          900,
		Truncated:      true,
		BaseSHAChanges: []store.BaseSHAChange{{BaseSHA: "abc", BuildID: "b1"}},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/trends?platform=aws&job=periodic-e2e&release_version=4.21&variant=ovn&milestone=Available")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "aws",
		JobName:        "periodic-e2e",
		ReleaseVersion: "4.21",
		Variant:        "ovn",
		Milestone:      "Available",
		Days:           30,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	if fake.trendsFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.trendsFilter, want)
	}

	got := decodeJSON[trendsResponse](t, rec.Body.Bytes())
	if got.Total != 900 || !got.Truncated {
		t.Errorf("total/truncated = %d/%v, want 900/true", got.Total, got.Truncated)
	}
	if len(got.Points) != 1 || len(got.Daily) != 1 || len(got.BaseSHAChanges) != 1 {
		t.Errorf("points/daily/base_sha_changes = %d/%d/%d, want 1/1/1",
			len(got.Points), len(got.Daily), len(got.BaseSHAChanges))
	}
	if got.Filter != want {
		t.Errorf("echoed filter = %+v, want %+v", got.Filter, want)
	}
}

func TestTrendsWithMetaNilSlicesEncodeArrays(t *testing.T) {
	fake := newFakeSRE()
	fake.trendsResult = &store.TrendsResult{}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/trends")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	for _, want := range []string{`"points":[]`, `"daily":[]`, `"base_sha_changes":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("body = %s, want %s", body, want)
		}
	}
}

func TestPassRate(t *testing.T) {
	fake := newFakeSRE()
	fake.passRate = &store.PassRateStats{
		PassRateItem: store.PassRateItem{Total: 10, Success: 8, Failure: 2, PassRatePct: 80},
		Platforms:    []store.PassRateItem{{Platform: "aws", Total: 10, Success: 8, PassRatePct: 80}},
		Daily:        []store.PassRateDayItem{{Day: "2026-01-01", Platform: "aws"}},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/passrate?platform=aws&job=periodic-e2e&release_version=4.21")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "aws",
		JobName:        "periodic-e2e",
		ReleaseVersion: "4.21",
		Days:           30,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	if fake.passRateFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.passRateFilter, want)
	}

	got := decodeJSON[passRateResponse](t, rec.Body.Bytes())
	if got.Overall.Total != 10 || got.Overall.Success != 8 {
		t.Errorf("overall = %+v, want total 10 success 8", got.Overall)
	}
	if len(got.Platforms) != 1 || got.Platforms[0].Platform != "aws" {
		t.Errorf("platforms = %+v, want one aws item", got.Platforms)
	}
	if len(got.Daily) != 1 || got.Daily[0].Day != "2026-01-01" {
		t.Errorf("daily = %+v, want one 2026-01-01 bucket", got.Daily)
	}
}

func TestPassRateNilSlicesEncodeArrays(t *testing.T) {
	fake := newFakeSRE()
	fake.passRate = &store.PassRateStats{}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/passrate")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	for _, want := range []string{`"platforms":[]`, `"daily":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("body = %s, want %s", body, want)
		}
	}
}

func TestSlowMode(t *testing.T) {
	fake := newFakeSRE()
	fake.slowMode = &store.SlowModeStats{
		Milestone:    "InitialVersionRollout",
		ThresholdSec: 1500,
		Platforms:    []store.SlowModeSummary{{Platform: "aws", Total: 4, SlowCount: 1, SlowPct: 25}},
		Histogram:    []store.SlowModeBucket{{Platform: "aws", Count: 1}},
		WorstRuns:    []store.SlowModeRun{{BuildID: "b1"}},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/slowmode?platform=aws&job=periodic-e2e&release_version=4.21&milestone=Available")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "aws",
		JobName:        "periodic-e2e",
		ReleaseVersion: "4.21",
		Milestone:      "Available",
		Days:           30,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	if fake.slowModeFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.slowModeFilter, want)
	}
	if fake.slowModeThreshold != store.DefaultSlowModeThresholdSec {
		t.Errorf("threshold = %v, want default %v", fake.slowModeThreshold, store.DefaultSlowModeThresholdSec)
	}

	got := decodeJSON[slowModeResponse](t, rec.Body.Bytes())
	if got.Milestone != "InitialVersionRollout" || got.ThresholdSec != 1500 {
		t.Errorf("milestone/threshold = %q/%v, want InitialVersionRollout/1500", got.Milestone, got.ThresholdSec)
	}
	if len(got.Platforms) != 1 || len(got.Histogram) != 1 || len(got.WorstRuns) != 1 {
		t.Errorf("platforms/histogram/worst_runs = %d/%d/%d, want 1/1/1",
			len(got.Platforms), len(got.Histogram), len(got.WorstRuns))
	}
}

func TestSlowModeThresholdOverride(t *testing.T) {
	tests := []struct {
		name   string
		target string
		want   float64
	}{
		{name: "custom threshold", target: "/api/v1/slowmode?threshold_sec=900", want: 900},
		{name: "negative falls back", target: "/api/v1/slowmode?threshold_sec=-5", want: store.DefaultSlowModeThresholdSec},
		{name: "junk falls back", target: "/api/v1/slowmode?threshold_sec=abc", want: store.DefaultSlowModeThresholdSec},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeSRE()
			fake.slowMode = &store.SlowModeStats{}
			h := newTestServer(t, fake)

			rec := doRequest(t, h, http.MethodGet, tc.target)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if fake.slowModeThreshold != tc.want {
				t.Errorf("threshold = %v, want %v", fake.slowModeThreshold, tc.want)
			}
		})
	}
}

func TestSlowModeNilSlicesEncodeArrays(t *testing.T) {
	fake := newFakeSRE()
	fake.slowMode = &store.SlowModeStats{}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/slowmode")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	for _, want := range []string{`"platforms":[]`, `"histogram":[]`, `"worst_runs":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("body = %s, want %s", body, want)
		}
	}
}

func TestPhases(t *testing.T) {
	fake := newFakeSRE()
	fake.phases = []store.PhaseWaterfallItem{{Platform: "aws", PhaseName: "provision", PhaseOrder: 1}}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/phases?platform=aws&job=periodic-e2e&release_version=4.21")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "aws",
		JobName:        "periodic-e2e",
		ReleaseVersion: "4.21",
		Days:           30,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	if fake.phasesFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.phasesFilter, want)
	}

	got := decodeJSON[struct {
		Filter store.TrendFilter          `json:"filter"`
		Phases []store.PhaseWaterfallItem `json:"phases"`
	}](t, rec.Body.Bytes())
	if got.Filter != want {
		t.Errorf("echoed filter = %+v, want %+v", got.Filter, want)
	}
	if len(got.Phases) != 1 || got.Phases[0].PhaseName != "provision" {
		t.Errorf("phases = %+v, want one provision item", got.Phases)
	}
}

func TestPhasesEmptyEncodesArray(t *testing.T) {
	fake := newFakeSRE()
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/phases")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"phases":[]`) {
		t.Errorf("body = %s, want \"phases\":[]", body)
	}
}

func TestVariants(t *testing.T) {
	fake := newFakeSRE()
	fake.variants = []store.VariantStatItem{{Platform: "aws", Variant: "ovn", Samples: 5, P50Sec: 100}}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/variants?job=periodic-e2e&release_version=4.21&milestone=Ready")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		JobName:        "periodic-e2e",
		ReleaseVersion: "4.21",
		Milestone:      "Ready",
		Days:           30,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	if fake.variantsFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.variantsFilter, want)
	}

	got := decodeJSON[struct {
		Filter   store.TrendFilter       `json:"filter"`
		Variants []store.VariantStatItem `json:"variants"`
	}](t, rec.Body.Bytes())
	if got.Filter != want {
		t.Errorf("echoed filter = %+v, want %+v", got.Filter, want)
	}
	if len(got.Variants) != 1 || got.Variants[0].Variant != "ovn" {
		t.Errorf("variants = %+v, want one ovn item", got.Variants)
	}
}

func TestVariantsEmptyEncodesArray(t *testing.T) {
	fake := newFakeSRE()
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/variants")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"variants":[]`) {
		t.Errorf("body = %s, want \"variants\":[]", body)
	}
}

func TestPromMetrics(t *testing.T) {
	p50, p95 := 120.0, 300.0
	fake := &fakePromStore{
		fakeStore: &fakeStore{},
		promSummary: &store.PromMetricsSummary{
			BuildsWithDump: 2,
			Gauges: []store.PromGaugeStat{{
				Platform:     "aws",
				MetricName:   "hypershift_hostedcluster_lifecycle_duration_seconds",
				Condition:    "Available",
				ResourceKind: "HostedCluster",
				Samples:      4,
				Builds:       2,
				P50Sec:       &p50,
				P95Sec:       &p95,
			}},
			Histograms: []store.PromHistogramStat{{
				Platform:      "azure",
				MetricName:    "hypershift_hostedcluster_condition_transition_duration_seconds",
				ResourceKind:  "HostedCluster",
				Condition:     "Available",
				Builds:        2,
				SampleCount:   4,
				MaxBucketLE:   2400,
				OverflowCount: 1,
			}},
		},
	}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet,
		"/api/v1/prommetrics?days=14&platform=aws&variant=public&only_success=false")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := store.TrendFilter{
		Platform:       "aws",
		Variant:        "public",
		Days:           14,
		ExcludeFlapped: true,
		OnlySuccess:    false,
	}
	if fake.promFilter != want {
		t.Errorf("filter = %+v, want %+v", fake.promFilter, want)
	}

	got := decodeJSON[store.PromMetricsSummary](t, rec.Body.Bytes())
	if got.BuildsWithDump != 2 {
		t.Errorf("builds_with_dump = %d, want 2", got.BuildsWithDump)
	}
	if len(got.Gauges) != 1 || got.Gauges[0].Condition != "Available" || got.Gauges[0].Samples != 4 {
		t.Errorf("gauges = %+v, want one Available gauge with 4 samples", got.Gauges)
	}
	if len(got.Histograms) != 1 || got.Histograms[0].MaxBucketLE != 2400 || got.Histograms[0].OverflowCount != 1 {
		t.Errorf("histograms = %+v, want one histogram with a 2400s ceiling and overflow", got.Histograms)
	}
}

func TestPromMetricsFallbackWithoutReader(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	rec := doRequest(t, h, http.MethodGet, "/api/v1/prommetrics?days=14")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	got := decodeJSON[store.PromMetricsSummary](t, rec.Body.Bytes())
	if got.BuildsWithDump != 0 || len(got.Gauges) != 0 || len(got.Histograms) != 0 {
		t.Errorf("summary = %+v, want an empty summary", got)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"gauges":[]`) || !strings.Contains(body, `"histograms":[]`) {
		t.Errorf("body = %s, want empty gauges and histograms arrays", body)
	}
}

func TestPromMetricsStoreError(t *testing.T) {
	fake := &fakePromStore{fakeStore: &fakeStore{}, promErr: errors.New("boom")}
	h := newTestServer(t, fake)

	rec := doRequest(t, h, http.MethodGet, "/api/v1/prommetrics")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if body := rec.Body.String(); !strings.Contains(body, "internal server error") {
		t.Errorf("body = %s, want the generic internal error message", body)
	}
}

func TestSREEndpointsRequireSREStore(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	for _, target := range []string{"/api/v1/passrate", "/api/v1/slowmode", "/api/v1/phases", "/api/v1/variants"} {
		t.Run(target, func(t *testing.T) {
			rec := doRequest(t, h, http.MethodGet, target)

			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotImplemented)
			}
		})
	}
}

func TestSREEndpointsStoreErrors(t *testing.T) {
	storeErr := errors.New("boom")
	tests := []struct {
		name   string
		target string
		fake   *fakeSREStore
	}{
		{name: "passrate", target: "/api/v1/passrate", fake: &fakeSREStore{fakeStore: &fakeStore{}, passRateErr: storeErr}},
		{name: "slowmode", target: "/api/v1/slowmode", fake: &fakeSREStore{fakeStore: &fakeStore{}, slowModeErr: storeErr}},
		{name: "phases", target: "/api/v1/phases", fake: &fakeSREStore{fakeStore: &fakeStore{}, phasesErr: storeErr}},
		{name: "variants", target: "/api/v1/variants", fake: &fakeSREStore{fakeStore: &fakeStore{}, variantsErr: storeErr}},
		{name: "trends", target: "/api/v1/trends", fake: &fakeSREStore{fakeStore: &fakeStore{}, trendsErr: storeErr}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestServer(t, tc.fake)

			rec := doRequest(t, h, http.MethodGet, tc.target)

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
			}
			if strings.Contains(rec.Body.String(), storeErr.Error()) {
				t.Errorf("body leaked the internal error: %s", rec.Body.String())
			}
		})
	}
}

func TestWriteErrKeepsExplicit4xxMessage(t *testing.T) {
	h := newTestServer(t, &fakeStore{})
	rec := httptest.NewRecorder()

	h.writeErr(rec, http.StatusBadRequest, errors.New("days must be positive"))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	got := decodeJSON[map[string]string](t, rec.Body.Bytes())
	if got["error"] != "days must be positive" {
		t.Errorf("error = %q, want the explicit validation message", got["error"])
	}
}

func TestMetricsEndpoint(t *testing.T) {
	provider := metrics.SnapshotProviderFunc(func(context.Context) (metrics.Snapshot, error) {
		return metrics.Snapshot{DBUp: true}, nil
	})
	h := New(&fakeStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)), WithMetrics(metrics.New(provider)))

	// A prior request must show up in the in-process RED counters.
	doRequest(t, h, http.MethodGet, "/healthz")

	rec := doRequest(t, h, http.MethodGet, "/metrics")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got, want := rec.Header().Get("Content-Type"), "text/plain; version=0.0.4; charset=utf-8"; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"hcp_perf_db_up 1",
		`hcp_perf_http_requests_total{method="GET",route="/healthz",status="200"} 1`,
		"hcp_perf_http_request_duration_seconds_count{method=\"GET\",route=\"/healthz\",status=\"200\"}",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

func TestMetricsEndpointAbsentWithoutOption(t *testing.T) {
	h := newTestServer(t, &fakeStore{})

	rec := doRequest(t, h, http.MethodGet, "/metrics")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	h := newTestServer(t, &fakeStore{})
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
		"Permissions-Policy":     "camera=(), microphone=(), geolocation=()",
		"Content-Security-Policy": "default-src 'self'; " +
			"script-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; " +
			"style-src 'self' 'unsafe-inline'; " +
			"img-src 'self' data:; " +
			"connect-src 'self'; " +
			"font-src 'self'; " +
			"frame-ancestors 'none'; " +
			"base-uri 'self'; " +
			"object-src 'none'",
	}

	for _, tc := range []struct {
		name     string
		target   string
		wantCode int
	}{
		{"html", "/", http.StatusOK},
		{"json", "/healthz", http.StatusOK},
		{"json-error", "/periodics/does-not-exist", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(t, h, http.MethodGet, tc.target)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantCode)
			}
			for header, value := range want {
				if got := rec.Header().Get(header); got != value {
					t.Errorf("%s = %q, want %q", header, got, value)
				}
			}
		})
	}
}

// TestWithoutPublicMetrics verifies the public mux drops /metrics while the RED
// counters keep recording, which is what a dedicated internal listener relies
// on.
func TestWithoutPublicMetrics(t *testing.T) {
	provider := metrics.SnapshotProviderFunc(func(context.Context) (metrics.Snapshot, error) {
		return metrics.Snapshot{DBUp: true}, nil
	})
	m := metrics.New(provider)
	h := New(&fakeStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithMetrics(m), WithoutPublicMetrics())

	doRequest(t, h, http.MethodGet, "/healthz")

	if rec := doRequest(t, h, http.MethodGet, "/metrics"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /metrics on the public mux = %d, want %d", rec.Code, http.StatusNotFound)
	}

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("internal metrics handler status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"hcp_perf_db_up 1",
		`hcp_perf_http_requests_total{method="GET",route="/healthz",status="200"} 1`,
		`hcp_perf_http_requests_total{method="GET",route="/metrics",status="404"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics body missing %q", want)
		}
	}
}

// TestIndexHTMLMilestonePanelsFullWidth guards the layout split: Milestone
// Trend and Milestone Waterfall must each live in their own full-width
// <section class="panel"> row, never sharing a cramped .grid-2 container,
// so 4 platforms x ~18 milestones stay legible.
func TestIndexHTMLMilestonePanelsFullWidth(t *testing.T) {
	h := newTestServer(t, &fakeStore{})
	rec := doRequest(t, h, http.MethodGet, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()

	// Each chart must open inside a full-width panel section.
	for _, tc := range []struct{ chartID, titleID string }{
		{"trendChart", "trendTitle"},
		{"breakdownChart", "breakdownTitle"},
	} {
		titleIdx := strings.Index(body, `id="`+tc.titleID+`"`)
		if titleIdx == -1 {
			t.Fatalf("missing %q", tc.titleID)
		}
		panicIdx := strings.Index(body, `id="`+tc.chartID+`"`)
		if panicIdx == -1 {
			t.Fatalf("missing %q", tc.chartID)
		}
		// The nearest <section> opening before the chart canvas must be a
		// full-width panel, not a grid-2 container.
		sectionIdx := strings.LastIndex(body[:panicIdx], `<section`)
		if sectionIdx == -1 {
			t.Fatalf("%s has no enclosing <section>", tc.chartID)
		}
		open := body[sectionIdx:panicIdx]
		if !strings.Contains(open, `class="panel"`) {
			t.Errorf("%s is not inside a full-width .panel section", tc.chartID)
		}
		if strings.Contains(open, `grid-2`) {
			t.Errorf("%s still shares a .grid-2 container", tc.chartID)
		}
	}

	// No .grid-2 section may contain both milestone charts.
	for _, chunk := range strings.Split(body, `<section class="grid-2">`)[1:] {
		if idx := strings.Index(chunk, `</section>`); idx != -1 {
			chunk = chunk[:idx]
		}
		if strings.Contains(chunk, `id="trendChart"`) && strings.Contains(chunk, `id="breakdownChart"`) {
			t.Error("trendChart and breakdownChart still share a .grid-2 section")
		}
	}
}
