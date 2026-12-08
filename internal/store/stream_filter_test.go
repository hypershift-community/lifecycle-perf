package store

import (
	"reflect"
	"strings"
	"testing"
)

// TestStreamPredicatesAppliedEverywhere pins the stream (job_type/branch)
// predicate into every query builder that the dashboard and the SRE views use,
// so a new endpoint cannot silently ignore the active stream.
func TestStreamPredicatesAppliedEverywhere(t *testing.T) {
	type builder struct {
		name        string
		build       func(filter filterValues) *sqlFilter
		wantClauses []string
		wantArgs    []any
	}

	builders := []builder{
		{
			name: "runFilterSQL",
			build: func(f filterValues) *sqlFilter {
				out := &sqlFilter{}
				runFilterSQL(out, f, "r")
				return out
			},
			wantClauses: []string{"r.job_type = $2", "r.branch = $3"},
			wantArgs:    []any{30, "periodic", "release-5.2"},
		},
		{
			name: "buildRunFilterWhere",
			build: func(f filterValues) *sqlFilter {
				return buildRunFilterWhere(RunFilter{
					JobType: f.JobType,
					Branch:  f.Branch,
				})
			},
			wantClauses: []string{"r.job_type = $1", "r.branch = $2"},
			wantArgs:    []any{"periodic", "release-5.2"},
		},
		{
			name: "buildMilestoneFilterSQL",
			build: func(f filterValues) *sqlFilter {
				return buildMilestoneFilterSQL(TrendFilter{
					JobType: f.JobType,
					Branch:  f.Branch,
				})
			},
			wantClauses: []string{"r.job_type = $2", "r.branch = $3"},
			wantArgs:    []any{30, "periodic", "release-5.2"},
		},
		{
			name: "buildPodFilterSQL",
			build: func(f filterValues) *sqlFilter {
				return buildPodFilterSQL(TrendFilter{
					JobType: f.JobType,
					Branch:  f.Branch,
				})
			},
			wantClauses: []string{"r.job_type = $2", "r.branch = $3"},
			wantArgs:    []any{30, "periodic", "release-5.2"},
		},
		{
			name: "buildTeardownFilterSQL",
			build: func(f filterValues) *sqlFilter {
				return buildTeardownFilterSQL(TrendFilter{
					JobType: f.JobType,
					Branch:  f.Branch,
				})
			},
			wantClauses: []string{"r.job_type = $2", "r.branch = $3"},
			wantArgs:    []any{30, "periodic", "release-5.2"},
		},
		{
			name: "phaseWaterfallFilterSQL",
			build: func(f filterValues) *sqlFilter {
				return phaseWaterfallFilterSQL(TrendFilter{
					JobType: f.JobType,
					Branch:  f.Branch,
				})
			},
			wantClauses: []string{"v.job_type = $2", "v.branch = $3"},
			wantArgs:    []any{30, "periodic", "release-5.2"},
		},
		{
			name: "buildPromMetricsRunFilter",
			build: func(f filterValues) *sqlFilter {
				return buildPromMetricsRunFilter(TrendFilter{
					JobType: f.JobType,
					Branch:  f.Branch,
				})
			},
			wantClauses: []string{"r.job_type = $2", "r.branch = $3"},
			wantArgs:    []any{14, "periodic", "release-5.2"},
		},
	}

	for _, b := range builders {
		t.Run(b.name, func(t *testing.T) {
			got := b.build(filterValues{JobType: "periodic", Branch: "release-5.2"})
			where := got.where()
			for _, clause := range b.wantClauses {
				if !strings.Contains(where, clause) {
					t.Errorf("where = %q, want clause %q", where, clause)
				}
			}
			if !reflect.DeepEqual(got.args, b.wantArgs) {
				t.Errorf("args = %v, want %v", got.args, b.wantArgs)
			}
		})
	}
}

// TestStreamPredicatesSkippedForEmptyAndAll verifies the dashboard's "all"
// sentinel and unset parameters never narrow a query, and that a lone set
// field still contributes its predicate.
func TestStreamPredicatesSkippedForEmptyAndAll(t *testing.T) {
	empty := &sqlFilter{}
	runFilterSQL(empty, filterValues{}, "r")
	if strings.Contains(empty.where(), "job_type") || strings.Contains(empty.where(), "branch") {
		t.Errorf("empty filter where = %q, want no stream clauses", empty.where())
	}

	all := &sqlFilter{}
	runFilterSQL(all, filterValues{JobType: "all", Branch: "all"}, "r")
	if strings.Contains(all.where(), "job_type") || strings.Contains(all.where(), "branch") {
		t.Errorf("all filter where = %q, want no stream clauses", all.where())
	}

	mixed := &sqlFilter{}
	runFilterSQL(mixed, filterValues{JobType: "presubmit", Branch: "all"}, "r")
	if !strings.Contains(mixed.where(), "r.job_type = $2") {
		t.Errorf("mixed filter where = %q, want job_type clause", mixed.where())
	}
	if strings.Contains(mixed.where(), "branch") {
		t.Errorf("mixed filter where = %q, want no branch clause", mixed.where())
	}
	if !reflect.DeepEqual(mixed.args, []any{30, "presubmit"}) {
		t.Errorf("mixed filter args = %v, want [30 presubmit]", mixed.args)
	}
}

// TestStreamPredicatesFollowFieldsIntoValues covers the mapping from the public
// filter types into the shared filterValues struct, which every builder reads.
func TestStreamPredicatesFollowFieldsIntoValues(t *testing.T) {
	trend := trendFilterValues(TrendFilter{JobType: "periodic", Branch: "release-5.1"})
	if trend.JobType != "periodic" || trend.Branch != "release-5.1" {
		t.Errorf("trendFilterValues = %+v, want stream fields copied", trend)
	}
	runs := runFilterValues(RunFilter{JobType: "presubmit", Branch: "main"})
	if runs.JobType != "presubmit" || runs.Branch != "main" {
		t.Errorf("runFilterValues = %+v, want stream fields copied", runs)
	}
}
