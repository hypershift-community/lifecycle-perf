package metrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHandlerRendersPrometheusExposition(t *testing.T) {
	lastScraped := time.Unix(1_700_000_000, 0)
	newestRun := time.Unix(1_699_990_000, 0)
	provider := SnapshotProviderFunc(func(context.Context) (Snapshot, error) {
		return Snapshot{
			LastScrapedAt: lastScraped,
			NewestRunAt:   newestRun,
			ScrapeLagSec:  42.5,
			DBUp:          true,
			Pool: PoolStats{
				AcquiredConns: 2,
				IdleConns:     3,
				TotalConns:    5,
				MaxConns:      8,
			},
			Platforms: []PlatformOutcomes{
				{Platform: "aws", Success: 8, Failure: 2, Aborted: 1, NoClusters: 1, PassRateRatio: 0.8},
				{Platform: "azure", Success: 4, Failure: 6, Aborted: 0, NoClusters: 0, PassRateRatio: 0.4},
			},
			Milestones: []MilestoneQuantiles{
				{Platform: "aws", Variant: "ci", Milestone: "InitialVersionRollout", P50Sec: 1250, P95Sec: 1810.5, Samples: 7},
			},
			SlowModes: []SlowModeRatio{
				{Platform: "aws", SlowRatio: 0.25, SlowCount: 2, TotalCount: 8},
			},
		}, nil
	})
	metrics := New(provider)

	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got, want := recorder.Header().Get("Content-Type"), "text/plain; version=0.0.4; charset=utf-8"; got != want {
		t.Fatalf("Content-Type = %q, want %q", got, want)
	}

	body := recorder.Body.String()
	values := sampleValues(t, body)
	assertValue(t, values, "hcp_perf_db_up", 1)
	assertValue(t, values, "hcp_perf_scrape_last_success_timestamp_seconds", float64(lastScraped.Unix()))
	assertValue(t, values, "hcp_perf_scrape_lag_seconds", 42.5)
	assertValue(t, values, "hcp_perf_newest_run_timestamp_seconds", float64(newestRun.Unix()))

	assertValue(t, values, `hcp_perf_db_pool_connections{state="acquired"}`, 2)
	assertValue(t, values, `hcp_perf_db_pool_connections{state="idle"}`, 3)
	assertValue(t, values, `hcp_perf_db_pool_connections{state="total"}`, 5)
	assertValue(t, values, `hcp_perf_db_pool_connections{state="max"}`, 8)

	assertValue(t, values, `hcp_perf_runs_pass_rate_ratio{platform="aws"}`, 0.8)
	assertValue(t, values, `hcp_perf_runs_pass_rate_ratio{platform="azure"}`, 0.4)
	assertValue(t, values, `hcp_perf_runs_total{platform="aws",outcome="SUCCESS"}`, 8)
	assertValue(t, values, `hcp_perf_runs_total{platform="aws",outcome="FAILURE"}`, 2)
	assertValue(t, values, `hcp_perf_runs_total{platform="aws",outcome="ABORTED"}`, 1)
	assertValue(t, values, `hcp_perf_runs_total{platform="aws",outcome="NO_CLUSTERS"}`, 1)
	assertValue(t, values, `hcp_perf_runs_total{platform="azure",outcome="SUCCESS"}`, 4)

	assertValue(t, values, `hcp_perf_slow_mode_ratio{platform="aws"}`, 0.25)
	assertValue(t, values, `hcp_perf_milestone_duration_seconds{platform="aws",variant="ci",milestone="InitialVersionRollout",quantile="0.5"}`, 1250)
	assertValue(t, values, `hcp_perf_milestone_duration_seconds{platform="aws",variant="ci",milestone="InitialVersionRollout",quantile="0.95"}`, 1810.5)
	assertValue(t, values, `hcp_perf_milestone_samples_total{platform="aws",variant="ci",milestone="InitialVersionRollout"}`, 7)

	for _, family := range []string{
		"hcp_perf_db_up",
		"hcp_perf_scrape_last_success_timestamp_seconds",
		"hcp_perf_scrape_lag_seconds",
		"hcp_perf_newest_run_timestamp_seconds",
		"hcp_perf_db_pool_connections",
		"hcp_perf_runs_pass_rate_ratio",
		"hcp_perf_runs_total",
		"hcp_perf_slow_mode_ratio",
		"hcp_perf_milestone_duration_seconds",
		"hcp_perf_milestone_samples_total",
		"hcp_perf_http_requests_total",
		"hcp_perf_http_request_duration_seconds",
	} {
		if !strings.Contains(body, "# HELP "+family+" ") {
			t.Errorf("missing HELP for %s", family)
		}
		if !strings.Contains(body, "# TYPE "+family+" ") {
			t.Errorf("missing TYPE for %s", family)
		}
	}
	if strings.Contains(body, "build_id") {
		t.Fatalf("exposition contains forbidden build_id label:\n%s", body)
	}
}

func TestExpositionEscapesLabelValues(t *testing.T) {
	metrics := New(SnapshotProviderFunc(func(context.Context) (Snapshot, error) {
		return Snapshot{
			DBUp: true,
			Platforms: []PlatformOutcomes{{
				Platform: "aws\"prod\\region\n1",
			}},
		}, nil
	}))

	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := recorder.Body.String()

	want := `hcp_perf_runs_pass_rate_ratio{platform="aws\"prod\\region\n1"} 0`
	if !strings.Contains(body, want) {
		t.Fatalf("escaped label value not found\r\nwant line: %s\r\nbody:\n%s", want, body)
	}
}

func TestExpositionIsOrderIndependent(t *testing.T) {
	metrics := New(nil)
	first := Snapshot{
		DBUp: true,
		Platforms: []PlatformOutcomes{
			{Platform: "aws", Success: 1, PassRateRatio: 1},
			{Platform: "azure", Failure: 1},
		},
		Milestones: []MilestoneQuantiles{
			{Platform: "azure", Variant: "ci", Milestone: "Available", P50Sec: 20, P95Sec: 30, Samples: 1},
			{Platform: "aws", Variant: "ci", Milestone: "InitialVersionRollout", P50Sec: 10, P95Sec: 15, Samples: 2},
		},
		SlowModes: []SlowModeRatio{
			{Platform: "azure", SlowRatio: 0.5},
			{Platform: "aws", SlowRatio: 0.1},
		},
	}
	second := first
	second.Platforms = []PlatformOutcomes{first.Platforms[1], first.Platforms[0]}
	second.Milestones = []MilestoneQuantiles{first.Milestones[1], first.Milestones[0]}
	second.SlowModes = []SlowModeRatio{first.SlowModes[1], first.SlowModes[0]}

	if got, want := metrics.render(second, httpSnapshot{}), metrics.render(first, httpSnapshot{}); got != want {
		t.Fatalf("render is not deterministic across input orderings:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestNormalizeRoute(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "/api/v1/runs/build-123", want: "/api/v1/runs/{id}"},
		{path: "/api/v1/runs/build-123/", want: "/api/v1/runs/{id}"},
		{path: "/api/v1/pr/42/report", want: "/api/v1/pr/{pr}/report"},
		{path: "/api/v1/pr/42/report/", want: "/api/v1/pr/{pr}/report"},
		{path: "/api/v1/runs", want: "/api/v1/runs"},
		{path: "/api/v1/summary", want: "/api/v1/summary"},
		{path: "/api/v1/passrate", want: "/api/v1/passrate"},
		{path: "/api/v1/slowmode", want: "/api/v1/slowmode"},
		{path: "/api/v1/phases", want: "/api/v1/phases"},
		{path: "/api/v1/variants", want: "/api/v1/variants"},
		{path: "/healthz", want: "/healthz"},
		{path: "/readyz", want: "/readyz"},
		{path: "/metrics", want: "/metrics"},
		{path: "/", want: "/"},
		{path: "", want: "/"},
		{path: "/api/v1/typo/123", want: "/api/v1/{unmatched}"},
		{path: "/assets/app.js", want: "/static/{asset}"},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			if got := NormalizeRoute(test.path); got != test.want {
				t.Fatalf("NormalizeRoute(%q) = %q, want %q", test.path, got, test.want)
			}
		})
	}
}

func TestInstrumentNormalizesRoutes(t *testing.T) {
	metrics := New(SnapshotProviderFunc(func(context.Context) (Snapshot, error) {
		return Snapshot{DBUp: true}, nil
	}))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/runs/{buildID}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /api/v1/pr/{pr}/report", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("report"))
	})
	mux.HandleFunc("GET /api/v1/summary", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("summary"))
	})
	instrumented := metrics.Instrument(mux)

	for _, path := range []string{
		"/api/v1/runs/build-a",
		"/api/v1/runs/build-b",
		"/api/v1/pr/42/report",
		"/api/v1/pr/99/report",
		"/api/v1/summary",
	} {
		recorder := httptest.NewRecorder()
		instrumented.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	}

	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := recorder.Body.String()
	values := sampleValues(t, body)

	assertValue(t, values, `hcp_perf_http_requests_total{method="GET",route="/api/v1/runs/{id}",status="201"}`, 2)
	assertValue(t, values, `hcp_perf_http_requests_total{method="GET",route="/api/v1/pr/{pr}/report",status="200"}`, 2)
	assertValue(t, values, `hcp_perf_http_requests_total{method="GET",route="/api/v1/summary",status="200"}`, 1)
	if strings.Contains(body, "build-a") || strings.Contains(body, "build-b") || strings.Contains(body, `"42"`) {
		t.Fatalf("dynamic path segment leaked into route label:\n%s", body)
	}

	assertValue(t, values, `hcp_perf_http_request_duration_seconds_count{method="GET",route="/api/v1/runs/{id}",status="201"}`, 2)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_bucket{method="GET",route="/api/v1/runs/{id}",status="201",le="+Inf"}`, 2)
}

func TestHistogramBucketsAreCumulative(t *testing.T) {
	metrics := New(nil)
	metrics.http.observe(http.MethodGet, "/slow", http.StatusOK, 7*time.Millisecond)
	metrics.http.observe(http.MethodGet, "/slow", http.StatusOK, 60*time.Millisecond)
	metrics.http.observe(http.MethodGet, "/slow", http.StatusOK, 11*time.Second)

	body := metrics.render(Snapshot{}, metrics.http.snapshot())
	values := sampleValues(t, body)

	assertValue(t, values, `hcp_perf_http_request_duration_seconds_bucket{method="GET",route="/slow",status="200",le="0.01"}`, 1)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_bucket{method="GET",route="/slow",status="200",le="0.05"}`, 1)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_bucket{method="GET",route="/slow",status="200",le="0.1"}`, 2)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_bucket{method="GET",route="/slow",status="200",le="10"}`, 2)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_bucket{method="GET",route="/slow",status="200",le="+Inf"}`, 3)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_count{method="GET",route="/slow",status="200"}`, 3)
}

func TestHandlerDegradesGracefullyWhenSnapshotProviderFails(t *testing.T) {
	metrics := New(SnapshotProviderFunc(func(context.Context) (Snapshot, error) {
		return Snapshot{DBUp: true, Pool: PoolStats{AcquiredConns: 9}}, errors.New("database unavailable")
	}))
	metrics.http.observe(http.MethodGet, "/healthz", http.StatusOK, time.Millisecond)

	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	body := recorder.Body.String()
	values := sampleValues(t, body)
	assertValue(t, values, "hcp_perf_db_up", 0)
	assertValue(t, values, `hcp_perf_db_pool_connections{state="acquired"}`, 0)
	assertValue(t, values, `hcp_perf_http_requests_total{method="GET",route="/healthz",status="200"}`, 1)
	if !strings.Contains(body, "# TYPE hcp_perf_db_up gauge") {
		t.Fatalf("degraded response is not valid exposition:\n%s", body)
	}
}

func TestNilProviderIsNotAPanic(t *testing.T) {
	metrics := New(nil)
	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "hcp_perf_db_up 0") {
		t.Fatalf("nil provider response = %d %q", recorder.Code, recorder.Body.String())
	}
}

func TestConcurrentInstrumentAndScrapes(t *testing.T) {
	metrics := New(SnapshotProviderFunc(func(context.Context) (Snapshot, error) {
		return Snapshot{
			DBUp: true,
			Platforms: []PlatformOutcomes{
				{Platform: "aws", Success: 1, PassRateRatio: 1},
			},
			Milestones: []MilestoneQuantiles{
				{Platform: "aws", Variant: "ci", Milestone: "InitialVersionRollout", P50Sec: 1, P95Sec: 2, Samples: 1},
			},
		}, nil
	}))
	handler := metrics.Instrument(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	const workers = 16
	const requestsPerWorker = 50
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for request := 0; request < requestsPerWorker; request++ {
				recorder := httptest.NewRecorder()
				path := fmt.Sprintf("/api/v1/runs/build-%d-%d", id, request)
				handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			}
		}(worker)
	}
	for scraper := 0; scraper < 4; scraper++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for scrape := 0; scrape < 25; scrape++ {
				recorder := httptest.NewRecorder()
				metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				if !strings.Contains(recorder.Body.String(), "hcp_perf_db_up 1") {
					t.Errorf("scrape did not render db_up")
					return
				}
			}
		}()
	}
	wg.Wait()

	recorder := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	values := sampleValues(t, recorder.Body.String())
	want := float64(workers * requestsPerWorker)
	assertValue(t, values, `hcp_perf_http_requests_total{method="GET",route="/api/v1/runs/{id}",status="204"}`, want)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_count{method="GET",route="/api/v1/runs/{id}",status="204"}`, want)
	assertValue(t, values, `hcp_perf_http_request_duration_seconds_bucket{method="GET",route="/api/v1/runs/{id}",status="204",le="+Inf"}`, want)
}

func TestFormatFloat(t *testing.T) {
	tests := []struct {
		value float64
		want  string
	}{
		{value: 0, want: "0"},
		{value: 0.01, want: "0.01"},
		{value: 1810.5, want: "1810.5"},
		{value: math.NaN(), want: "NaN"},
		{value: mathInf(1), want: "+Inf"},
		{value: mathInf(-1), want: "-Inf"},
	}
	for _, test := range tests {
		if got := formatFloat(test.value); got != test.want {
			t.Fatalf("formatFloat(%v) = %q, want %q", test.value, got, test.want)
		}
	}
}

func mathInf(sign int) float64 {
	return math.Inf(sign)
}

func sampleValues(t *testing.T, out string) map[string]float64 {
	t.Helper()
	values := make(map[string]float64)
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.LastIndexByte(line, ' ')
		if idx < 0 {
			t.Fatalf("malformed sample line %q", line)
		}
		value, err := strconv.ParseFloat(line[idx+1:], 64)
		if err != nil {
			t.Fatalf("parse value in sample line %q: %v", line, err)
		}
		values[line[:idx]] = value
	}
	return values
}

func assertValue(t *testing.T, values map[string]float64, key string, want float64) {
	t.Helper()
	got, ok := values[key]
	if !ok {
		t.Fatalf("missing sample %s", key)
	}
	if got != want {
		t.Fatalf("%s = %v, want %v", key, got, want)
	}
}
