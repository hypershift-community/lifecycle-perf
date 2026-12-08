package store

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeReleaseVersions(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{
			name: "ci tags collapse to minor streams, newest first",
			in: []string{
				"5.2.0-0.ci-2026-12-08-094914-test-ci-op-r4sg48sv-latest",
				"5.2.0-0.ci-2026-12-07-094914-test-ci-op-aaaa1111-latest",
				"5.1.0-0.ci-2026-12-08-094914-test-ci-op-bbbb2222-latest",
				"5.0.0-0.ci-2026-12-01-094914-test-ci-op-cccc3333-latest",
				"4.21.0",
				"4.9.0",
			},
			want: []string{"5.2", "5.1", "5.0", "4.21", "4.9"},
		},
		{
			name: "numeric compare keeps 4.21 above 4.9",
			in:   []string{"4.9.0", "4.21.0", "4.20.0"},
			want: []string{"4.21", "4.20", "4.9"},
		},
		{
			name: "already minor streams are kept",
			in:   []string{"5.2", "4.21", "5.2"},
			want: []string{"5.2", "4.21"},
		},
		{
			name: "5.20 is its own stream, not 5.2",
			in:   []string{"5.20.0", "5.2.0-0.ci-x"},
			want: []string{"5.20", "5.2"},
		},
		{
			name: "non-version fallbacks follow streams ascending",
			in:   []string{"nightly", "4.19.0", "", "   ", "4.x.0"},
			want: []string{"4.19", "4.x.0", "nightly"},
		},
		{
			name: "whitespace is trimmed",
			in:   []string{" 5.2.0-abc ", "beta"},
			want: []string{"5.2", "beta"},
		},
		{name: "empty", in: nil, want: []string{}},
		{name: "only blanks", in: []string{"", "  "}, want: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeReleaseVersions(tc.in)
			if got == nil {
				t.Fatal("normalizeReleaseVersions returned nil, want empty slice")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("normalizeReleaseVersions = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNormalizeReleaseMinor(t *testing.T) {
	cases := map[string]string{
		"5.2.0-0.ci-2026-12-08-094914-test-ci-op-r4sg48sv-latest": "5.2",
		"4.21.0":        "4.21",
		"5.2":           "5.2",
		"7.0.0-nightly": "7.0",
		" 5.2.0-abc  ":  "5.2",
		"5":             "5",
		"5.2x":          "5.2x",
		"nightly":       "nightly",
		"":              "",
	}
	for in, want := range cases {
		if got := normalizeReleaseMinor(in); got != want {
			t.Errorf("normalizeReleaseMinor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsMinorReleaseVersion(t *testing.T) {
	cases := map[string]bool{
		"5.2":        true,
		"4.21":       true,
		" 5.2 ":      true,
		"4.19.0":     false,
		"5.2.0-0.ci": false,
		"5.2x":       false,
		"5":          false,
		".5":         false,
		"5.":         false,
		"all":        false,
		"":           false,
	}
	for in, want := range cases {
		if got := isMinorReleaseVersion(in); got != want {
			t.Errorf("isMinorReleaseVersion(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestReleaseVersionFilterSQL(t *testing.T) {
	cases := []struct {
		name       string
		rv         string
		wantClause string
		wantArgs   []any
	}{
		{
			name:       "minor stream matches exact or dotted prefix",
			rv:         "5.2",
			wantClause: "(c.release_version = $1 OR c.release_version LIKE $2)",
			wantArgs:   []any{"5.2", "5.2.%"},
		},
		{
			name:       "full version keeps exact equality",
			rv:         "4.19.0",
			wantClause: "c.release_version = $1",
			wantArgs:   []any{"4.19.0"},
		},
		{
			name:       "full ci tag keeps exact equality",
			rv:         "5.2.0-0.ci-2026-12-08-094914-test-ci-op-r4sg48sv-latest",
			wantClause: "c.release_version = $1",
			wantArgs:   []any{"5.2.0-0.ci-2026-12-08-094914-test-ci-op-r4sg48sv-latest"},
		},
		{name: "all is dropped", rv: "all"},
		{name: "empty is dropped", rv: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &sqlFilter{}
			appendReleaseVersionFilter(f, "c.release_version", tc.rv)
			where := f.where()
			if !strings.Contains(where, tc.wantClause) {
				t.Fatalf("where = %q, want clause %q", where, tc.wantClause)
			}
			if tc.wantClause != "" && strings.Contains(where, "LIKE") != strings.Contains(tc.wantClause, "LIKE") {
				t.Errorf("where = %q, LIKE presence does not match %q", where, tc.wantClause)
			}
			if !reflect.DeepEqual(f.args, tc.wantArgs) {
				t.Errorf("args = %v, want %v", f.args, tc.wantArgs)
			}
		})
	}
}

func TestReleaseVersionFilterAppliesEverywhere(t *testing.T) {
	minor := filterValues{ReleaseVersion: "5.2"}

	runFilter := &sqlFilter{}
	runReleaseFilterSQL(runFilter, minor, "r")
	if where := runFilter.where(); !strings.Contains(where,
		"EXISTS (SELECT 1 FROM cluster_timings crv WHERE crv.build_id = r.build_id AND (crv.release_version = $1 OR crv.release_version LIKE $2))") {
		t.Errorf("run release filter where = %q", where)
	}
	if !reflect.DeepEqual(runFilter.args, []any{"5.2", "5.2.%"}) {
		t.Errorf("run release filter args = %v", runFilter.args)
	}

	clusterFilter := &sqlFilter{}
	clusterFilterSQL(clusterFilter, minor, "ct")
	if where := clusterFilter.where(); !strings.Contains(where, "(ct.release_version = $1 OR ct.release_version LIKE $2)") {
		t.Errorf("cluster filter where = %q", where)
	}
	if !reflect.DeepEqual(clusterFilter.args, []any{"5.2", "5.2.%"}) {
		t.Errorf("cluster filter args = %v", clusterFilter.args)
	}

	phaseFilter := phaseWaterfallFilterSQL(TrendFilter{ReleaseVersion: "5.2"})
	if where := phaseFilter.where(); !strings.Contains(where, "(v.release_version = $2 OR v.release_version LIKE $3)") {
		t.Errorf("phase waterfall where = %q", where)
	}
	if !reflect.DeepEqual(phaseFilter.args, []any{30, "5.2", "5.2.%"}) {
		t.Errorf("phase waterfall args = %v", phaseFilter.args)
	}

	full := filterValues{ReleaseVersion: "4.19.0"}
	exactRun := &sqlFilter{}
	runReleaseFilterSQL(exactRun, full, "r")
	if where := exactRun.where(); !strings.Contains(where, "crv.release_version = $1") || strings.Contains(where, "LIKE") {
		t.Errorf("full version run filter where = %q", where)
	}
	exactCluster := &sqlFilter{}
	clusterFilterSQL(exactCluster, full, "ct")
	if where := exactCluster.where(); !strings.Contains(where, "ct.release_version = $1") || strings.Contains(where, "LIKE") {
		t.Errorf("full version cluster filter where = %q", where)
	}
	exactPhase := phaseWaterfallFilterSQL(TrendFilter{ReleaseVersion: "4.19.0"})
	if where := exactPhase.where(); !strings.Contains(where, "v.release_version = $2") || strings.Contains(where, "LIKE") {
		t.Errorf("full version phase waterfall where = %q", where)
	}
}
