package parser

import (
	"math"
	"testing"
	"time"
)

func TestParseDestroyGuestsLog(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		platform string
		raw      string
		want     []TeardownTiming
	}{
		{
			name:     "aws interleaved clusters",
			platform: "aws",
			raw: `2026/12/02 14:02:59 Destroying cluster public-114c483186 (public, infraID=public-114c483186)
2026/12/02 14:03:00 Destroying cluster private-8f9e0a1b2c (private, infraID=private-8f9e0a1b2c)
{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:03:05Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"private-8f9e0a1b2c"}
some unstructured progress line
{"level":"info","ts":"2026-12-02T14:09:18Z","msg":"Destroying infrastructure","infraID":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:10:00Z","msg":"Destroying infrastructure","infraID":"private-8f9e0a1b2c"}
{"level":"info","ts":"2026-12-02T14:09:41Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-114c483186","infraID":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:10:30Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"private-8f9e0a1b2c","infraID":"private-8f9e0a1b2c"}
{"level":"info","ts":"2026-12-02T14:10:31Z","msg":"Finalized hosted cluster","namespace":"clusters","name":"private-8f9e0a1b2c"}
{"level":"info","ts":"2026-12-02T14:10:32Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"private-8f9e0a1b2c"
{"level":"info","ts":"not-a-timestamp","msg":"Deleting hosted cluster","namespace":"clusters","name":"bogus-1111111111"}
`,
			want: []TeardownTiming{
				{
					Variant:         "private",
					ClusterName:     "private-8f9e0a1b2c",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:05Z"),
					HCDestroySec:    float64Ptr(415),
					InfraDestroySec: float64Ptr(30),
					TotalDestroySec: float64Ptr(445),
					Succeeded:       true,
				},
				{
					Variant:         "public",
					ClusterName:     "public-114c483186",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:00Z"),
					HCDestroySec:    float64Ptr(378),
					InfraDestroySec: float64Ptr(23),
					TotalDestroySec: float64Ptr(401),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "azure role assignment then main resource group",
			platform: "Azure",
			raw: `2026/12/02 17:04:59 Destroying cluster public-a9258745dd (public, infraID=public-a9258745dd)
{"level":"info","ts":"2026-12-02T17:05:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-a9258745dd"}
{"level":"info","ts":"2026-12-02T17:31:16Z","msg":"Deleted role assignment","scope":"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/public-a9258745dd-public-a9258745dd/providers/Microsoft.Authorization/roleAssignments/abc"}
{"level":"info","ts":"2026-12-02T17:31:47Z","msg":"Deleting main resource group","resource-group":"public-a9258745dd-public-a9258745dd"}
{"level":"info","ts":"2026-12-02T17:40:00Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-a9258745dd","infraID":"public-a9258745dd"}
`,
			want: []TeardownTiming{
				{
					Variant:         "public",
					ClusterName:     "public-a9258745dd",
					Platform:        "azure",
					StartedAt:       mustParseTime(t, "2026-12-02T17:05:00Z"),
					HCDestroySec:    float64Ptr(1576),
					InfraDestroySec: float64Ptr(524),
					TotalDestroySec: float64Ptr(2100),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "azure resource group event before cluster name discovered",
			platform: "azure",
			raw: `{"level":"info","ts":"2026-12-02T17:31:16Z","msg":"Deleted role assignment","scope":"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/public-a9258745dd-public-a9258745dd/providers/Microsoft.Authorization/roleAssignments/abc"}
{"level":"info","ts":"2026-12-02T17:05:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-a9258745dd"}
{"level":"info","ts":"2026-12-02T17:31:47Z","msg":"Deleting main resource group","resource-group":"public-a9258745dd-public-a9258745dd"}
{"level":"info","ts":"2026-12-02T17:40:00Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-a9258745dd","infraID":"public-a9258745dd"}
`,
			want: []TeardownTiming{
				{
					Variant:         "public",
					ClusterName:     "public-a9258745dd",
					Platform:        "azure",
					StartedAt:       mustParseTime(t, "2026-12-02T17:05:00Z"),
					HCDestroySec:    float64Ptr(1576),
					InfraDestroySec: float64Ptr(524),
					TotalDestroySec: float64Ptr(2100),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "gcp reports a total-only teardown (no HC vs Infra split)",
			platform: "gcp",
			raw: `2026/12/02 14:02:59 Destroying cluster default-a73961cb7b (default, infraID=default-a73961cb7b)
{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Found hosted cluster","namespace":"clusters","name":"default-a73961cb7b"}
{"level":"info","ts":"2026-12-02T14:03:05Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"default-a73961cb7b"}
{"level":"info","ts":"2026-12-02T14:09:41Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"default-a73961cb7b","infraID":"default-a73961cb7b"}
`,
			want: []TeardownTiming{
				{
					Variant:         "default",
					ClusterName:     "default-a73961cb7b",
					Platform:        "gcp",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:00Z"),
					HCDestroySec:    nil,
					InfraDestroySec: nil,
					TotalDestroySec: float64Ptr(401),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "kubevirt reports a total-only teardown keyed by hashed cluster name",
			platform: "kubevirt",
			raw: `{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Found hosted cluster","namespace":"clusters","name":"936867c5e1a429184fd5"}
{"level":"info","ts":"2026-12-02T14:03:02Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"936867c5e1a429184fd5"}
{"level":"info","ts":"2026-12-02T14:07:30Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"936867c5e1a429184fd5"}
`,
			want: []TeardownTiming{
				{
					Variant:         "936867c5e1a429184fd5",
					ClusterName:     "936867c5e1a429184fd5",
					Platform:        "kubevirt",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:00Z"),
					HCDestroySec:    nil,
					InfraDestroySec: nil,
					TotalDestroySec: float64Ptr(270),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "incomplete teardown is not successful",
			platform: "aws",
			raw: `{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:09:18Z","msg":"Destroying infrastructure","infraID":"public-114c483186"}
`,
			want: []TeardownTiming{
				{
					Variant:         "public",
					ClusterName:     "public-114c483186",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:00Z"),
					HCDestroySec:    float64Ptr(378),
					InfraDestroySec: nil,
					TotalDestroySec: nil,
					Succeeded:       false,
				},
			},
		},
		{
			name:     "start only yields no derived durations",
			platform: "aws",
			raw: `{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-114c483186"}
`,
			want: []TeardownTiming{
				{
					Variant:         "public",
					ClusterName:     "public-114c483186",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:00Z"),
					HCDestroySec:    nil,
					InfraDestroySec: nil,
					TotalDestroySec: nil,
					Succeeded:       false,
				},
			},
		},
		{
			name:     "fallback messages and earliest timestamps win",
			platform: "aws",
			raw: `{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:02:50Z","msg":"Found hosted cluster","namespace":"clusters","name":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:03:10Z","msg":"Marking cleanup of cloud resources for hosted cluster","namespace":"clusters","name":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:09:18Z","msg":"Destroying infrastructure","infraID":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:09:50Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:09:41Z","msg":"Finalized hosted cluster","namespace":"clusters","name":"public-114c483186"}
`,
			want: []TeardownTiming{
				{
					Variant:         "public",
					ClusterName:     "public-114c483186",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:02:50Z"),
					HCDestroySec:    float64Ptr(388),
					InfraDestroySec: float64Ptr(23),
					TotalDestroySec: float64Ptr(411),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "mixed success within one teardown log",
			platform: "aws",
			raw: `{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-aaa111bbb222"}
{"level":"info","ts":"2026-12-02T14:04:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"private-ccc333ddd444"}
{"level":"info","ts":"2026-12-02T14:10:00Z","msg":"Destroying infrastructure","infraID":"public-aaa111bbb222"}
{"level":"info","ts":"2026-12-02T14:11:00Z","msg":"Destroying infrastructure","infraID":"private-ccc333ddd444"}
{"level":"info","ts":"2026-12-02T14:12:00Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-aaa111bbb222","infraID":"public-aaa111bbb222"}
`,
			want: []TeardownTiming{
				{
					Variant:         "private",
					ClusterName:     "private-ccc333ddd444",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:04:00Z"),
					HCDestroySec:    float64Ptr(420),
					InfraDestroySec: nil,
					TotalDestroySec: nil,
					Succeeded:       false,
				},
				{
					Variant:         "public",
					ClusterName:     "public-aaa111bbb222",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:00Z"),
					HCDestroySec:    float64Ptr(420),
					InfraDestroySec: float64Ptr(120),
					TotalDestroySec: float64Ptr(540),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "completion without infrastructure milestone",
			platform: "aws",
			raw: `{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-114c483186"}
{"level":"info","ts":"2026-12-02T14:20:00Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-114c483186"}
`,
			want: []TeardownTiming{
				{
					Variant:         "public",
					ClusterName:     "public-114c483186",
					Platform:        "aws",
					StartedAt:       mustParseTime(t, "2026-12-02T14:03:00Z"),
					HCDestroySec:    nil,
					InfraDestroySec: nil,
					TotalDestroySec: float64Ptr(1020),
					Succeeded:       true,
				},
			},
		},
		{
			name:     "no parseable events",
			platform: "aws",
			raw: `random plain text
2026/12/02 14:02:59 Destroying cluster public-114c483186 (public, infraID=public-114c483186)
{"level":"info","ts":"2026-12-02T14:03:00Z","msg":"Deleting hosted cluster"
`,
			want: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseDestroyGuestsLog(tc.platform, []byte(tc.raw))
			requireTeardownTimings(t, got, tc.want)
		})
	}
}

func TestParseHostedClusterTeardown(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		wantCloud *float64
		wantHC    *float64
		wantOK    bool
	}{
		{
			name: "both destroy conditions present",
			raw: `metadata:
  name: public-a9258745dd
  namespace: clusters
  deletionTimestamp: "2026-12-02T15:40:00Z"
status:
  conditions:
  - type: CloudResourcesDestroyed
    status: "True"
    lastTransitionTime: "2026-12-02T16:02:00Z"
  - type: Available
    status: "False"
    lastTransitionTime: "2026-12-02T15:41:00Z"
  - type: HostedClusterDestroyed
    status: "True"
    lastTransitionTime: "2026-12-02T16:30:00Z"
`,
			wantCloud: float64Ptr(1320),
			wantHC:    float64Ptr(3000),
			wantOK:    true,
		},
		{
			name: "only cloud resources destroyed",
			raw: `metadata:
  deletionTimestamp: "2026-12-02T15:40:00Z"
status:
  conditions:
  - type: CloudResourcesDestroyed
    status: "True"
    lastTransitionTime: "2026-12-02T16:02:00Z"
`,
			wantCloud: float64Ptr(1320),
			wantHC:    nil,
			wantOK:    true,
		},
		{
			name: "transition before deletion timestamp clamps to zero",
			raw: `metadata:
  deletionTimestamp: "2026-12-02T15:40:00Z"
status:
  conditions:
  - type: CloudResourcesDestroyed
    status: "True"
    lastTransitionTime: "2026-12-02T15:39:00Z"
`,
			wantCloud: float64Ptr(0),
			wantHC:    nil,
			wantOK:    true,
		},
		{
			name: "condition status false is ignored",
			raw: `metadata:
  deletionTimestamp: "2026-12-02T15:40:00Z"
status:
  conditions:
  - type: CloudResourcesDestroyed
    status: "False"
    lastTransitionTime: "2026-12-02T16:02:00Z"
  - type: HostedClusterDestroyed
    status: "False"
    lastTransitionTime: "2026-12-02T16:30:00Z"
`,
			wantCloud: nil,
			wantHC:    nil,
			wantOK:    false,
		},
		{
			name: "missing deletion timestamp",
			raw: `metadata:
  name: public-a9258745dd
status:
  conditions:
  - type: CloudResourcesDestroyed
    status: "True"
    lastTransitionTime: "2026-12-02T16:02:00Z"
`,
			wantCloud: nil,
			wantHC:    nil,
			wantOK:    false,
		},
		{
			name: "invalid deletion timestamp",
			raw: `metadata:
  deletionTimestamp: yesterday
status:
  conditions:
  - type: CloudResourcesDestroyed
    status: "True"
    lastTransitionTime: "2026-12-02T16:02:00Z"
`,
			wantCloud: nil,
			wantHC:    nil,
			wantOK:    false,
		},
		{
			name:      "malformed yaml",
			raw:       `metadata: [unclosed`,
			wantCloud: nil,
			wantHC:    nil,
			wantOK:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotCloud, gotHC, gotOK := ParseHostedClusterTeardown([]byte(tc.raw))
			if gotOK != tc.wantOK {
				t.Errorf("ok = %v, want %v", gotOK, tc.wantOK)
			}
			requireOptionalSeconds(t, "CloudResourcesDestroyedSec", gotCloud, tc.wantCloud)
			requireOptionalSeconds(t, "HostedClusterDestroyedSec", gotHC, tc.wantHC)
		})
	}
}

func TestParseDestroyTimestamp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    time.Time
		wantErr bool
	}{
		{
			name: "RFC3339 string",
			raw:  `"2026-12-02T14:03:00Z"`,
			want: mustParseTime(t, "2026-12-02T14:03:00Z"),
		},
		{
			name: "RFC3339Nano string",
			raw:  `"2026-12-02T14:03:00.123456789Z"`,
			want: time.Date(2026, 12, 2, 14, 3, 0, 123456789, time.UTC),
		},
		{
			name: "Unix epoch float",
			raw:  `1796733456.5`,
			want: time.Unix(1796733456, 500000000).UTC(),
		},
		{
			name: "Unix epoch integer",
			raw:  `1796733456`,
			want: time.Unix(1796733456, 0).UTC(),
		},
		{
			name:    "non-timestamp string",
			raw:     `"not-a-timestamp"`,
			wantErr: true,
		},
		{
			name:    "non-numeric JSON value",
			raw:     `true`,
			wantErr: true,
		},
		{
			name:    "missing timestamp",
			raw:     ``,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseDestroyTimestamp([]byte(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseDestroyTimestamp(%q) = %v, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDestroyTimestamp(%q) returned error: %v", tc.raw, err)
			}
			if !got.Equal(tc.want) {
				t.Errorf("parseDestroyTimestamp(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

// TestParseDestroyGuestsLogV1E2EZapTimestamps covers the legacy e2e layout,
// whose destroy.log timestamps are Unix epoch float64s and whose HostedClusters
// live in e2e-clusters-<id> namespaces.
func TestParseDestroyGuestsLogV1E2EZapTimestamps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		platform      string
		raw           string
		wantCluster   string
		wantVariant   string
		wantStartedAt time.Time
		wantHC        float64
		wantInfra     float64
		wantTotal     float64
		wantSucceeded bool
	}{
		{
			name:     "aws v1 e2e",
			platform: "aws",
			raw: `{"level":"info","ts":1796733456.665302,"msg":"Found hosted cluster","namespace":"e2e-clusters-d6drn","name":"create-cluster-xvw9t"}
{"level":"info","ts":1796733460.665302,"msg":"Deleting hosted cluster","namespace":"e2e-clusters-d6drn","name":"create-cluster-xvw9t"}
{"level":"info","ts":1796733800.665302,"msg":"Destroying infrastructure","infraID":"create-cluster-xvw9t"}
{"level":"info","ts":1796733900.665302,"msg":"Successfully destroyed cluster and infrastructure","namespace":"e2e-clusters-d6drn","name":"create-cluster-xvw9t","infraID":"create-cluster-xvw9t"}`,
			wantCluster:   "create-cluster-xvw9t",
			wantVariant:   "create-cluster-xvw9t",
			wantStartedAt: time.Unix(1796733456, 665302000).UTC(),
			wantHC:        344,
			wantInfra:     100,
			wantTotal:     444,
			wantSucceeded: true,
		},
		{
			name:     "azure v1 e2e real 4.21 e2e-aks log",
			platform: "azure",
			raw: `{"ts":1796735879.3050342,"msg":"Found hosted cluster","namespace":"e2e-clusters-q5dqg","name":"create-cluster-nlbc4"}
{"ts":1796736109.4446247,"msg":"Deleted role assignment","scope":"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/create-cluster-nlbc4-create-cluster-nlbc4/providers/Microsoft.Authorization/roleAssignments/abc"}
{"ts":1796736142.6673787,"msg":"Successfully cleaned up all role assignments","infraID":"create-cluster-nlbc4"}
{"ts":1796736142.667981,"msg":"Deleting main resource group","resource-group":"create-cluster-nlbc4-create-cluster-nlbc4"}
{"ts":1796736419.7430193,"msg":"Successfully destroyed cluster and infrastructure","namespace":"e2e-clusters-q5dqg","name":"create-cluster-nlbc4","infraID":"create-cluster-nlbc4"}`,
			wantCluster:   "create-cluster-nlbc4",
			wantVariant:   "create-cluster-nlbc4",
			wantStartedAt: time.Unix(1796735879, 305034000).UTC(),
			wantHC:        230.1395905,
			wantInfra:     310.2983947,
			wantTotal:     540.4379852,
			wantSucceeded: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseDestroyGuestsLog(tc.platform, []byte(tc.raw))
			if len(got) != 1 {
				t.Fatalf("got %d teardown timings, want 1: %+v", len(got), got)
			}
			timing := got[0]
			if timing.ClusterName != tc.wantCluster || timing.Variant != tc.wantVariant || timing.Platform != tc.platform {
				t.Errorf("identity = (cluster=%q, variant=%q, platform=%q), want (%q, %q, %q)",
					timing.ClusterName, timing.Variant, timing.Platform, tc.wantCluster, tc.wantVariant, tc.platform)
			}
			if diff := timing.StartedAt.Sub(tc.wantStartedAt); diff < -time.Microsecond || diff > time.Microsecond {
				t.Errorf("StartedAt = %v, want %v", timing.StartedAt, tc.wantStartedAt)
			}
			requireSecondsNear(t, "HCDestroySec", timing.HCDestroySec, tc.wantHC)
			requireSecondsNear(t, "InfraDestroySec", timing.InfraDestroySec, tc.wantInfra)
			requireSecondsNear(t, "TotalDestroySec", timing.TotalDestroySec, tc.wantTotal)
			if timing.Succeeded != tc.wantSucceeded {
				t.Errorf("Succeeded = %v, want %v", timing.Succeeded, tc.wantSucceeded)
			}
		})
	}
}

// requireSecondsNear tolerates the sub-microsecond rounding that zap epoch
// float64 timestamps pick up at 2026 magnitudes.
func requireSecondsNear(t *testing.T, label string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", label, want)
	}
	if math.Abs(*got-want) > 1e-6 {
		t.Errorf("%s = %v, want %v", label, *got, want)
	}
}

func requireTeardownTimings(t *testing.T, got, want []TeardownTiming) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d teardown timings, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Variant != w.Variant || g.ClusterName != w.ClusterName || g.Platform != w.Platform {
			t.Errorf("timing[%d] identity = (variant=%q, cluster=%q, platform=%q), want (variant=%q, cluster=%q, platform=%q)",
				i, g.Variant, g.ClusterName, g.Platform, w.Variant, w.ClusterName, w.Platform)
		}
		if !g.StartedAt.Equal(w.StartedAt) {
			t.Errorf("timing[%d] StartedAt = %v, want %v", i, g.StartedAt, w.StartedAt)
		}
		if g.Succeeded != w.Succeeded {
			t.Errorf("timing[%d] Succeeded = %v, want %v", i, g.Succeeded, w.Succeeded)
		}
		requireOptionalSeconds(t, "HCDestroySec", g.HCDestroySec, w.HCDestroySec)
		requireOptionalSeconds(t, "InfraDestroySec", g.InfraDestroySec, w.InfraDestroySec)
		requireOptionalSeconds(t, "TotalDestroySec", g.TotalDestroySec, w.TotalDestroySec)
	}
}

func requireOptionalSeconds(t *testing.T, label string, got, want *float64) {
	t.Helper()
	if want == nil {
		requireNilSeconds(t, label, got)
		return
	}
	requireSeconds(t, label, got, *want)
}

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}
