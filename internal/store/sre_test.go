package store

import (
	"strings"
	"testing"
	"time"
)

func TestReverseTrendPoints(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(ids ...string) []TrendPoint {
		points := make([]TrendPoint, 0, len(ids))
		for i, id := range ids {
			points = append(points, TrendPoint{BuildID: id, StartedAt: base.Add(time.Duration(i) * time.Hour)})
		}
		return points
	}
	cases := []struct {
		name string
		in   []TrendPoint
		want []string
	}{
		{name: "nil", in: nil, want: []string{}},
		{name: "single", in: mk("a"), want: []string{"a"}},
		{name: "even", in: mk("a", "b", "c", "d"), want: []string{"d", "c", "b", "a"}},
		{name: "odd", in: mk("a", "b", "c"), want: []string{"c", "b", "a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reverseTrendPoints(tc.in)
			if len(tc.in) != len(tc.want) {
				t.Fatalf("len = %d, want %d", len(tc.in), len(tc.want))
			}
			for i, want := range tc.want {
				if tc.in[i].BuildID != want {
					t.Errorf("index %d = %q, want %q", i, tc.in[i].BuildID, want)
				}
			}
		})
	}
}

func TestTrendPointLimit(t *testing.T) {
	cases := []struct {
		name      string
		milestone string
		want      int
	}{
		{name: "single milestone", milestone: "InitialVersionRollout", want: 10000},
		{name: "all milestones", milestone: "all", want: 2000},
		{name: "unset milestone", milestone: "", want: 2000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trendPointLimit(TrendFilter{Milestone: tc.milestone}); got != tc.want {
				t.Errorf("trendPointLimit(%q) = %d, want %d", tc.milestone, got, tc.want)
			}
		})
	}
}

func TestPercentOrZero(t *testing.T) {
	cases := []struct {
		num, den int
		want     float64
	}{
		{num: 1, den: 2, want: 50},
		{num: 2, den: 3, want: 66.66666666666666},
		{num: 0, den: 5, want: 0},
		{num: 3, den: 0, want: 0},
		{num: 3, den: -1, want: 0},
	}
	for _, tc := range cases {
		if got := percentOrZero(tc.num, tc.den); got != tc.want {
			t.Errorf("percentOrZero(%d, %d) = %v, want %v", tc.num, tc.den, got, tc.want)
		}
	}
}

func TestPassRateItemComputeRates(t *testing.T) {
	item := PassRateItem{Total: 10, Success: 6, Failure: 2, Aborted: 2, NoClusters: 0}
	item.computeRates()
	if item.PassRatePct != 60 {
		t.Errorf("pass rate = %v, want 60", item.PassRatePct)
	}
	if item.PassRateExclAbortedPct != 75 {
		t.Errorf("pass rate excl aborted = %v, want 75", item.PassRateExclAbortedPct)
	}

	allAborted := PassRateItem{Total: 3, Aborted: 3}
	allAborted.computeRates()
	if allAborted.PassRateExclAbortedPct != 0 {
		t.Errorf("all-aborted rate = %v, want 0 (no divide by zero)", allAborted.PassRateExclAbortedPct)
	}
}

func TestTrendFilterSQLAppliesEverySelection(t *testing.T) {
	filter := TrendFilter{
		Platform:       "aws",
		JobName:        "periodic-hcp",
		Variant:        "default",
		ReleaseVersion: "4.19.0",
		Milestone:      "InitialVersionRollout",
		Days:           7,
		ExcludeFlapped: true,
		OnlySuccess:    true,
	}
	f := buildMilestoneFilterSQL(filter)
	if len(f.args) != 7 {
		t.Fatalf("args = %v, want 7 bound values", f.args)
	}
	if f.args[0] != 7 {
		t.Errorf("days arg = %v, want 7", f.args[0])
	}
	wantClauses := []string{
		"r.started_at >= NOW() - make_interval(days => $1)",
		"r.platform = $2",
		"r.job_name = $3",
		"EXISTS (SELECT 1 FROM cluster_timings crv WHERE crv.build_id = r.build_id AND crv.release_version = $4)",
		"r.result = 'SUCCESS'",
		"ct.variant = $5",
		"ct.release_version = $6",
		"mt.milestone = $7",
		"mt.flapped_likely = FALSE",
	}
	where := f.where()
	for _, want := range wantClauses {
		if !strings.Contains(where, want) {
			t.Errorf("where clause missing %q in %q", want, where)
		}
	}
}

func TestTrendFilterSQLDefaultsTo30Days(t *testing.T) {
	f := buildMilestoneFilterSQL(TrendFilter{})
	where := f.where()
	if !strings.Contains(where, "make_interval(days => $1)") || f.args[0] != 30 {
		t.Errorf("default window = %q with args %v, want 30 days", where, f.args)
	}
	if strings.Contains(where, "job_name") || strings.Contains(where, "variant") || strings.Contains(where, "flapped") {
		t.Errorf("empty filter should not add optional clauses: %q", where)
	}
}

func TestPodAndTeardownFilterSQL(t *testing.T) {
	filter := TrendFilter{Platform: "azure", Variant: "default", Days: 3, ExcludeFlapped: true}

	pod := buildPodFilterSQL(filter)
	podWhere := pod.where()
	for _, want := range []string{
		"r.platform = $2",
		"p.variant = $3",
		"p.flapped = FALSE",
	} {
		if !strings.Contains(podWhere, want) {
			t.Errorf("pod where missing %q in %q", want, podWhere)
		}
	}

	teardown := buildTeardownFilterSQL(filter)
	teardownWhere := teardown.where()
	if !strings.Contains(teardownWhere, "t.variant = $3") {
		t.Errorf("teardown where missing variant clause in %q", teardownWhere)
	}
	if strings.Contains(teardownWhere, "flapped") {
		t.Errorf("teardown where must not drop runs/teardowns on pod flap flag: %q", teardownWhere)
	}
}

func TestBuildRunFilterWhereAppliesNewFilters(t *testing.T) {
	f := buildRunFilterWhere(RunFilter{
		Platform:       "aws",
		JobName:        "periodic-hcp",
		Variant:        "default",
		ReleaseVersion: "4.19.0",
		Days:           14,
		OnlySuccess:    true,
		ExcludeFlapped: true,
	})
	where := f.where()
	for _, want := range []string{
		"r.started_at >= NOW() - make_interval(days => $1)",
		"r.platform = $2",
		"r.job_name = $3",
		"cvar.variant = $4",
		"crv.release_version = $5",
		"r.result = 'SUCCESS'",
	} {
		if !strings.Contains(where, want) {
			t.Errorf("where missing %q in %q", want, where)
		}
	}
	if strings.Contains(where, "flapped") {
		t.Errorf("run list where must not drop whole runs on milestone flap flag: %q", where)
	}
}

func TestPoolMetricsFromNilStat(t *testing.T) {
	if got := poolMetrics(nil); got != (PoolMetrics{}) {
		t.Errorf("poolMetrics(nil) = %+v, want zero value", got)
	}
}
