package prreport

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestBuildClassifiesComparisons(t *testing.T) {
	baseline := func(samples int, p50, p95 float64) *Baseline {
		return &Baseline{
			Platform:  "aws",
			Variant:   "public",
			Milestone: "Available",
			Samples:   samples,
			P50Sec:    p50,
			P95Sec:    p95,
		}
	}
	float := func(v float64) *float64 { return &v }

	tests := []struct {
		name                string
		sample              Sample
		baseline            *Baseline
		wantStatus          Status
		wantBaselineSamples int
		wantDeltaSec        *float64
		wantDeltaPct        *float64
		wantP95             *float64
	}{
		{
			name:                "regression by percent and absolute thresholds",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 130},
			baseline:            baseline(5, 100, 120),
			wantStatus:          StatusRegression,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(30),
			wantDeltaPct:        float(30),
			wantP95:             float(120),
		},
		{
			name:                "regression at exact percent and delta boundary",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 180},
			baseline:            baseline(5, 150, 170),
			wantStatus:          StatusRegression,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(30),
			wantDeltaPct:        float(20),
			wantP95:             float(170),
		},
		{
			name:                "above p95 but under percent threshold is not a regression",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 235},
			baseline:            baseline(5, 200, 230),
			wantStatus:          StatusNeutral,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(35),
			wantDeltaPct:        float(17.5),
			wantP95:             float(230),
		},
		{
			name:                "thresholds cleared but within p95 is not a regression",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 180},
			baseline:            baseline(5, 150, 200),
			wantStatus:          StatusNeutral,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(30),
			wantDeltaPct:        float(20),
			wantP95:             float(200),
		},
		{
			name:                "exactly at p95 is not a regression",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 150},
			baseline:            baseline(5, 100, 150),
			wantStatus:          StatusNeutral,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(50),
			wantDeltaPct:        float(50),
			wantP95:             float(150),
		},
		{
			name:                "untrusted p95 falls back to p50 ceiling",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 130},
			baseline:            baseline(2, 100, 200),
			wantStatus:          StatusRegression,
			wantBaselineSamples: 2,
			wantDeltaSec:        float(30),
			wantDeltaPct:        float(30),
			wantP95:             float(200),
		},
		{
			name:                "trusted p95 suppresses the same value as noise",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 130},
			baseline:            baseline(minP95Samples, 100, 200),
			wantStatus:          StatusNeutral,
			wantBaselineSamples: minP95Samples,
			wantDeltaSec:        float(30),
			wantDeltaPct:        float(30),
			wantP95:             float(200),
		},
		{
			name:                "noise: large percent but under thirty second delta",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 100},
			baseline:            baseline(5, 80, 120),
			wantStatus:          StatusNeutral,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(20),
			wantDeltaPct:        float(25),
			wantP95:             float(120),
		},
		{
			name:                "improvement",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 150},
			baseline:            baseline(5, 200, 230),
			wantStatus:          StatusImprovement,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(-50),
			wantDeltaPct:        float(-25),
			wantP95:             float(230),
		},
		{
			name:                "improvement at exact percent and delta boundary",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 170},
			baseline:            baseline(5, 200, 230),
			wantStatus:          StatusImprovement,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(-30),
			wantDeltaPct:        float(-15),
			wantP95:             float(230),
		},
		{
			name:                "small improvement is suppressed as noise",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 80},
			baseline:            baseline(5, 100, 120),
			wantStatus:          StatusNeutral,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(-20),
			wantDeltaPct:        float(-20),
			wantP95:             float(120),
		},
		{
			name:       "missing baseline",
			sample:     Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 90},
			baseline:   nil,
			wantStatus: StatusNoBaseline,
		},
		{
			name:                "baseline with no samples",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 90},
			baseline:            baseline(0, 100, 120),
			wantStatus:          StatusNoBaseline,
			wantBaselineSamples: 0,
		},
		{
			name:                "baseline with non-positive p50",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 90},
			baseline:            baseline(5, 0, 120),
			wantStatus:          StatusNoBaseline,
			wantBaselineSamples: 5,
		},
		{
			name:                "neutral within thresholds",
			sample:              Sample{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 110},
			baseline:            baseline(5, 100, 120),
			wantStatus:          StatusNeutral,
			wantBaselineSamples: 5,
			wantDeltaSec:        float(10),
			wantDeltaPct:        float(10),
			wantP95:             float(120),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var baselines []Baseline
			if tt.baseline != nil {
				baselines = []Baseline{*tt.baseline}
			}

			report := Build(1, 30, []Sample{tt.sample}, baselines)
			if len(report.Comparisons) != 1 {
				t.Fatalf("got %d comparisons, want 1", len(report.Comparisons))
			}
			got := report.Comparisons[0]

			if got.Status != tt.wantStatus {
				t.Errorf("Status = %q, want %q", got.Status, tt.wantStatus)
			}
			if got.BaselineSamples != tt.wantBaselineSamples {
				t.Errorf("BaselineSamples = %d, want %d", got.BaselineSamples, tt.wantBaselineSamples)
			}
			assertFloatPtr(t, "DeltaSec", got.DeltaSec, tt.wantDeltaSec)
			assertFloatPtr(t, "DeltaPct", got.DeltaPct, tt.wantDeltaPct)
			assertFloatPtr(t, "BaselineP95Sec", got.BaselineP95Sec, tt.wantP95)
			if tt.wantStatus == StatusNoBaseline {
				if got.BaselineP50Sec != nil {
					t.Errorf("BaselineP50Sec = %v, want nil", *got.BaselineP50Sec)
				}
			} else if got.BaselineP50Sec == nil {
				t.Errorf("BaselineP50Sec = nil, want non-nil")
			}
		})
	}
}

func TestBuildVerdictAndCounts(t *testing.T) {
	sample := func(milestone string, duration float64) Sample {
		return Sample{Platform: "aws", Variant: "public", Milestone: milestone, DurationSec: duration}
	}
	baseline := func(milestone string, p50 float64) Baseline {
		return Baseline{Platform: "aws", Variant: "public", Milestone: milestone, Samples: 5, P50Sec: p50, P95Sec: p50 * 1.2}
	}

	tests := []struct {
		name             string
		samples          []Sample
		baselines        []Baseline
		wantVerdict      string
		wantRegressions  int
		wantImprovements int
	}{
		{
			name:        "no samples yields no_data",
			wantVerdict: "no_data",
		},
		{
			name:        "all neutral yields ok",
			samples:     []Sample{sample("Available", 105)},
			baselines:   []Baseline{baseline("Available", 100)},
			wantVerdict: "ok",
		},
		{
			name:             "single improvement yields improved",
			samples:          []Sample{sample("Available", 150)},
			baselines:        []Baseline{baseline("Available", 200)},
			wantVerdict:      "improved",
			wantImprovements: 1,
		},
		{
			name:             "regression dominates an improvement",
			samples:          []Sample{sample("Available", 150), sample("Ready", 140)},
			baselines:        []Baseline{baseline("Available", 200), baseline("Ready", 100)},
			wantVerdict:      "regression",
			wantRegressions:  1,
			wantImprovements: 1,
		},
		{
			name:        "missing baselines alone do not make no_data",
			samples:     []Sample{sample("Available", 100)},
			wantVerdict: "ok",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := Build(7, 14, tt.samples, tt.baselines)
			if report.Verdict != tt.wantVerdict {
				t.Errorf("Verdict = %q, want %q", report.Verdict, tt.wantVerdict)
			}
			if report.RegressionCount != tt.wantRegressions {
				t.Errorf("RegressionCount = %d, want %d", report.RegressionCount, tt.wantRegressions)
			}
			if report.ImprovementCount != tt.wantImprovements {
				t.Errorf("ImprovementCount = %d, want %d", report.ImprovementCount, tt.wantImprovements)
			}
			if report.Comparisons == nil {
				t.Errorf("Comparisons = nil, want non-nil slice")
			}
		})
	}
}

func TestBuildKeepsLatestSamplePerMilestone(t *testing.T) {
	samples := []Sample{
		{Platform: "aws", Variant: "public", Milestone: "Available", BuildID: "111", SpyglassURL: "https://example.com/111", DurationSec: 100},
		{Platform: "aws", Variant: "public", Milestone: "Available", BuildID: "222", SpyglassURL: "https://example.com/222", DurationSec: 150},
		{Platform: "aws", Variant: "public", Milestone: "Ready", BuildID: "222", DurationSec: 60},
	}

	report := Build(9, 30, samples, nil)
	if len(report.Comparisons) != 2 {
		t.Fatalf("got %d comparisons, want 2", len(report.Comparisons))
	}

	var available Comparison
	for _, comparison := range report.Comparisons {
		if comparison.Milestone == "Available" {
			available = comparison
		}
	}
	if available.PRDurationSec != 150 {
		t.Errorf("PRDurationSec = %v, want latest 150", available.PRDurationSec)
	}
	if available.BuildID != "222" {
		t.Errorf("BuildID = %q, want latest %q", available.BuildID, "222")
	}
	if available.SpyglassURL != "https://example.com/222" {
		t.Errorf("SpyglassURL = %q, want latest run", available.SpyglassURL)
	}
}

func TestBuildCollapsesEquivalentMilestones(t *testing.T) {
	sample := func(platform, milestone string, duration float64) Sample {
		return Sample{Platform: platform, Variant: "public", Milestone: milestone, DurationSec: duration}
	}
	slowBaseline := func(platform, milestone string) Baseline {
		return Baseline{Platform: platform, Variant: "public", Milestone: milestone, Samples: 5, P50Sec: 100, P95Sec: 120}
	}

	tests := []struct {
		name            string
		samples         []Sample
		baselines       []Baseline
		wantKept        []string
		wantRegressions int
	}{
		{
			name: "readiness aliases collapse to Ready",
			samples: []Sample{
				sample("aws", "Ready", 900),
				sample("aws", "AllMachinesReady", 950),
				sample("aws", "AllNodesHealthy", 980),
			},
			baselines: []Baseline{
				slowBaseline("aws", "Ready"),
				slowBaseline("aws", "AllMachinesReady"),
				slowBaseline("aws", "AllNodesHealthy"),
			},
			wantKept:        []string{"aws/public/Ready"},
			wantRegressions: 1,
		},
		{
			name: "highest-priority alias survives when Ready is absent",
			samples: []Sample{
				sample("aws", "AllMachinesReady", 950),
				sample("aws", "AllNodesHealthy", 980),
			},
			baselines: []Baseline{
				slowBaseline("aws", "AllMachinesReady"),
				slowBaseline("aws", "AllNodesHealthy"),
			},
			wantKept:        []string{"aws/public/AllMachinesReady"},
			wantRegressions: 1,
		},
		{
			name: "rollout aliases collapse to InitialVersionRollout",
			samples: []Sample{
				sample("aws", "InitialVersionRollout", 900),
				sample("aws", "ClusterVersionAvailable", 950),
			},
			baselines: []Baseline{
				slowBaseline("aws", "InitialVersionRollout"),
				slowBaseline("aws", "ClusterVersionAvailable"),
			},
			wantKept:        []string{"aws/public/InitialVersionRollout"},
			wantRegressions: 1,
		},
		{
			name: "aliases on different platforms stay independent",
			samples: []Sample{
				sample("aws", "Ready", 900),
				sample("azure", "AllNodesHealthy", 900),
			},
			wantKept: []string{"aws/public/Ready", "azure/public/AllNodesHealthy"},
		},
		{
			name: "single alias is kept unchanged",
			samples: []Sample{
				sample("aws", "ClusterVersionAvailable", 950),
			},
			wantKept: []string{"aws/public/ClusterVersionAvailable"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := Build(1, 30, tt.samples, tt.baselines)
			if report.RegressionCount != tt.wantRegressions {
				t.Errorf("RegressionCount = %d, want %d", report.RegressionCount, tt.wantRegressions)
			}
			if len(report.Comparisons) != len(tt.wantKept) {
				t.Fatalf("got %d comparisons, want %d", len(report.Comparisons), len(tt.wantKept))
			}
			for i, want := range tt.wantKept {
				got := report.Comparisons[i]
				gotKey := got.Platform + "/" + got.Variant + "/" + got.Milestone
				if gotKey != want {
					t.Errorf("comparison[%d] = %q, want %q", i, gotKey, want)
				}
			}
		})
	}
}

func TestFormatMarkdownCollapsesEquivalentMilestones(t *testing.T) {
	samples := []Sample{
		{Platform: "aws", Variant: "public", Milestone: "Ready", DurationSec: 900},
		{Platform: "aws", Variant: "public", Milestone: "AllMachinesReady", DurationSec: 950},
		{Platform: "aws", Variant: "public", Milestone: "AllNodesHealthy", DurationSec: 980},
		{Platform: "aws", Variant: "public", Milestone: "InitialVersionRollout", DurationSec: 700},
		{Platform: "aws", Variant: "public", Milestone: "ClusterVersionAvailable", DurationSec: 720},
	}
	baselines := []Baseline{
		{Platform: "aws", Variant: "public", Milestone: "Ready", Samples: 5, P50Sec: 100, P95Sec: 120},
		{Platform: "aws", Variant: "public", Milestone: "AllMachinesReady", Samples: 5, P50Sec: 100, P95Sec: 120},
		{Platform: "aws", Variant: "public", Milestone: "AllNodesHealthy", Samples: 5, P50Sec: 100, P95Sec: 120},
		{Platform: "aws", Variant: "public", Milestone: "InitialVersionRollout", Samples: 5, P50Sec: 100, P95Sec: 120},
		{Platform: "aws", Variant: "public", Milestone: "ClusterVersionAvailable", Samples: 5, P50Sec: 100, P95Sec: 120},
	}

	report := Build(42, 30, samples, baselines)
	got := FormatMarkdown(report)

	if report.RegressionCount != 2 {
		t.Errorf("RegressionCount = %d, want 2", report.RegressionCount)
	}
	if !strings.Contains(got, "**2** comparison(s) · **2** regression(s)") {
		t.Errorf("markdown should count only canonical milestones:\n%s", got)
	}
	for _, redundant := range []string{"AllMachinesReady", "AllNodesHealthy", "ClusterVersionAvailable"} {
		if strings.Contains(got, redundant) {
			t.Errorf("markdown should not mention redundant milestone %q:\n%s", redundant, got)
		}
	}
}

func TestBuildSortsDeterministically(t *testing.T) {
	samples := []Sample{
		{Platform: "azure", Variant: "public", Milestone: "AlphaCustom"},
		{Platform: "aws", Variant: "public", Milestone: "ZetaCustom"},
		{Platform: "aws", Variant: "private", Milestone: "Available"},
		{Platform: "aws", Variant: "public", Milestone: "Ready"},
		{Platform: "aws", Variant: "public", Milestone: "Available"},
		{Platform: "aws", Variant: "public", Milestone: "InitialVersionRollout"},
		{Platform: "aws", Variant: "public", Milestone: "AlphaCustom"},
	}

	report := Build(1, 30, samples, nil)
	want := []string{
		"aws/private/Available",
		"aws/public/InitialVersionRollout",
		"aws/public/Available",
		"aws/public/Ready",
		"aws/public/AlphaCustom",
		"aws/public/ZetaCustom",
		"azure/public/AlphaCustom",
	}
	if len(report.Comparisons) != len(want) {
		t.Fatalf("got %d comparisons, want %d", len(report.Comparisons), len(want))
	}
	for i, wantKey := range want {
		got := report.Comparisons[i]
		gotKey := got.Platform + "/" + got.Variant + "/" + got.Milestone
		if gotKey != wantKey {
			t.Errorf("comparison[%d] = %q, want %q", i, gotKey, wantKey)
		}
	}
}

func TestBuildEmptySamples(t *testing.T) {
	report := Build(0, 30, nil, nil)

	if report.Verdict != "no_data" {
		t.Errorf("Verdict = %q, want %q", report.Verdict, "no_data")
	}
	if len(report.Comparisons) != 0 {
		t.Errorf("len(Comparisons) = %d, want 0", len(report.Comparisons))
	}
	if report.Comparisons == nil {
		t.Errorf("Comparisons = nil, want empty non-nil slice")
	}
	if report.RegressionCount != 0 || report.ImprovementCount != 0 {
		t.Errorf("counts = (%d, %d), want (0, 0)", report.RegressionCount, report.ImprovementCount)
	}
}

func TestFormatMarkdown(t *testing.T) {
	samples := []Sample{
		{
			Platform:    "aws",
			Variant:     "public",
			Milestone:   "Available",
			BuildID:     "123",
			SpyglassURL: "https://example.com/run",
			DurationSec: 750,
		},
		{
			Platform:    "aws",
			Variant:     "public",
			Milestone:   "Ready",
			BuildID:     "123",
			SpyglassURL: "https://example.com/run",
			DurationSec: 45,
		},
	}
	baselines := []Baseline{
		{Platform: "aws", Variant: "public", Milestone: "Available", Samples: 5, P50Sec: 600, P95Sec: 720},
	}

	got := FormatMarkdown(Build(42, 30, samples, baselines))

	wantLines := []string{
		"## PR #42 Performance Report — 🔴 Regression",
		"Baseline: other presubmits (last **30** days) p50/p95.",
		"**2** comparison(s) · **1** regression(s) · **0** improvement(s)",
		"| Platform | Variant | Milestone | PR | Baseline p50 (p95) | Delta | Status | Run |",
		"| aws | public | Available | 12m 30s | 10m (12m) | +2m 30s (+25.0%) | 🔴 regression | [run](https://example.com/run) |",
		"| aws | public | Ready | 45s | — | — | ⚫ no baseline | [run](https://example.com/run) |",
	}
	for _, line := range wantLines {
		if !strings.Contains(got, line) {
			t.Errorf("FormatMarkdown output missing line:\n%s\n\nfull output:\n%s", line, got)
		}
	}
}

func TestFormatMarkdownWithoutComparisons(t *testing.T) {
	got := FormatMarkdown(Build(7, 14, nil, nil))

	wantLines := []string{
		"## PR #7 Performance Report — ⚪ No data",
		"last **14** days",
		"_No HostedCluster/NodePool milestone samples were found for this PR._",
	}
	for _, line := range wantLines {
		if !strings.Contains(got, line) {
			t.Errorf("FormatMarkdown output missing %q:\n%s", line, got)
		}
	}
	if strings.Contains(got, "| Platform |") {
		t.Errorf("empty report should not render a table:\n%s", got)
	}
}

func TestFmtDuration(t *testing.T) {
	tests := []struct {
		seconds float64
		want    string
	}{
		{seconds: 0, want: "0s"},
		{seconds: 45, want: "45s"},
		{seconds: -45, want: "-45s"},
		{seconds: 59.6, want: "1m"},
		{seconds: 60, want: "1m"},
		{seconds: 90, want: "1m 30s"},
		{seconds: 754, want: "12m 34s"},
		{seconds: 250.4, want: "4m 10s"},
		{seconds: -130, want: "-2m 10s"},
		{seconds: 3600, want: "1h"},
		{seconds: 3723, want: "1h 2m 3s"},
	}

	for _, tt := range tests {
		if got := fmtDuration(tt.seconds); got != tt.want {
			t.Errorf("fmtDuration(%v) = %q, want %q", tt.seconds, got, tt.want)
		}
	}
}

func TestSignedPercent(t *testing.T) {
	tests := []struct {
		percent float64
		want    string
	}{
		{percent: 18.24, want: "+18.2%"},
		{percent: 0, want: "0.0%"},
		{percent: -15, want: "-15.0%"},
	}

	for _, tt := range tests {
		if got := signedPercent(tt.percent); got != tt.want {
			t.Errorf("signedPercent(%v) = %q, want %q", tt.percent, got, tt.want)
		}
	}
}

func TestJSONFieldNames(t *testing.T) {
	sampleJSON, err := json.Marshal(Sample{})
	if err != nil {
		t.Fatalf("marshal sample: %v", err)
	}
	assertJSONKeys(t, string(sampleJSON),
		"platform", "job_name", "build_id", "spyglass_url", "variant", "milestone", "duration_sec")

	reportJSON, err := json.Marshal(Build(1, 30,
		[]Sample{{Platform: "aws", Variant: "public", Milestone: "Available", DurationSec: 130}},
		[]Baseline{{Platform: "aws", Variant: "public", Milestone: "Available", Samples: 5, P50Sec: 100, P95Sec: 120}},
	))
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	assertJSONKeys(t, string(reportJSON),
		"pr_number", "baseline_days", "verdict", "regression_count", "improvement_count", "comparisons",
		"baseline_p50_sec", "baseline_p95_sec", "baseline_samples", "delta_sec", "delta_pct", "status", "pr_duration_sec")
}

func assertJSONKeys(t *testing.T, payload string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if !strings.Contains(payload, `"`+key+`"`) {
			t.Errorf("JSON payload missing key %q: %s", key, payload)
		}
	}
}

func assertFloatPtr(t *testing.T, name string, got, want *float64) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s = %v, want nil", name, *got)
		}
		return
	}
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, *want)
	}
	if math.Abs(*got-*want) > 1e-9 {
		t.Errorf("%s = %v, want %v", name, *got, *want)
	}
}
