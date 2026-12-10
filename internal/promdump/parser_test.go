package promdump

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	multiMetricJSON := []byte(`{
		"status": "success",
		"data": {
			"resultType": "matrix",
			"result": [
				{
					"metric": {
						"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
						"namespace": "clusters",
						"name": "public-a9258745dd",
						"_id": "1"
					},
					"values": [[1700000000, "120"], [1700000060, "NaN"], [1700000120, "300.5"]]
				},
				{
					"metric": {
						"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
						"namespace": "clusters",
						"name": "private-b123456789",
						"_id": "2"
					},
					"values": [[1700000000, "80"], [1700000060, "95"]]
				},
				{
					"metric": {
						"__name__": "hypershift_cluster_initial_rolling_out_duration_seconds",
						"namespace": "clusters",
						"name": "public-a9258745dd",
						"_id": "1"
					},
					"values": [[1700000000, "10"], [1700000030, "600"]]
				},
				{
					"metric": {
						"__name__": "hypershift_cluster_deleting_duration_seconds",
						"namespace": "clusters",
						"name": "public-a9258745dd",
						"_id": "1"
					},
					"values": [[1700000100, "5"], [1700000200, "+Inf"], [1700000300, "-Inf"]]
				},
				{
					"metric": {
						"__name__": "hypershift_cluster_guest_cloud_resources_deleting_duration_seconds",
						"namespace": "clusters",
						"name": "public-a9258745dd",
						"_id": "1"
					},
					"values": []
				},
				{
					"metric": {
						"__name__": "hypershift_cluster_upgrading_duration_seconds",
						"namespace": "clusters",
						"name": "public-a9258745dd",
						"_id": "1"
					},
					"values": [[1700000000, "999"]]
				}
			]
		}
	}`)

	gzippedJSON := gzipJSON(t, []byte(`{
		"status": "success",
		"data": {
			"resultType": "matrix",
			"result": [
				{
					"metric": {
						"__name__": "hypershift_cluster_guest_cloud_resources_deleting_duration_seconds",
						"namespace": "clusters",
						"name": "etcd-sharded-c0ffee1234"
					},
					"values": [[1700001000, "45"], [1700001060, "NaN"]]
				}
			]
		}
	}`))

	tests := []struct {
		name        string
		raw         []byte
		want        []Observation
		wantErr     bool
		errContains string
	}{
		{
			name: "plain JSON with multiple metrics and clusters",
			raw:  multiMetricJSON,
			want: []Observation{
				{
					MetricName:       waitingInitialAvailabilityMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "public-a9258745dd",
					Variant:          "public",
					Condition:        "Available",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     300.5,
					ObservedAt:       time.Unix(1700000120, 0).UTC(),
				},
				{
					MetricName:       waitingInitialAvailabilityMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "private-b123456789",
					Variant:          "private",
					Condition:        "Available",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     95,
					ObservedAt:       time.Unix(1700000060, 0).UTC(),
				},
				{
					MetricName:       initialRollingOutMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "public-a9258745dd",
					Variant:          "public",
					Condition:        "InitialVersionRollout",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     600,
					ObservedAt:       time.Unix(1700000030, 0).UTC(),
				},
				{
					MetricName:       deletingMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "public-a9258745dd",
					Variant:          "public",
					Condition:        "Deleting",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     5,
					ObservedAt:       time.Unix(1700000100, 0).UTC(),
				},
			},
		},
		{
			name: "gzipped JSON is auto-detected",
			raw:  gzippedJSON,
			want: []Observation{
				{
					MetricName:       guestCloudResourcesDeletingMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "etcd-sharded-c0ffee1234",
					Variant:          "etcd-sharded",
					Condition:        "CloudResourcesDestroyed",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     45,
					ObservedAt:       time.Unix(1700001000, 0).UTC(),
				},
			},
		},
		{
			name: "NaN, infinities, empty and unparsable values are skipped",
			raw: []byte(`{
				"status": "success",
				"data": {
					"resultType": "matrix",
					"result": [
						{
							"metric": {
								"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
								"namespace": "clusters",
								"name": "x-deadbeef00"
							},
							"values": [[1700000000, "NaN"], [1700000060, "+Inf"], [1700000120, "-Inf"], [1700000180, ""]]
						},
						{
							"metric": {
								"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
								"namespace": "clusters",
								"name": "y-deadbeef00"
							},
							"values": []
						},
						{
							"metric": {
								"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
								"namespace": "clusters",
								"name": "z-deadbeef00"
							},
							"values": [[1700000000, "not-a-number"]]
						}
					]
				}
			}`),
		},
		{
			name: "missing cluster name leaves variant empty",
			raw: []byte(`{
				"status": "success",
				"data": {
					"resultType": "matrix",
					"result": [
						{
							"metric": {
								"__name__": "hypershift_cluster_initial_rolling_out_duration_seconds",
								"namespace": "clusters"
							},
							"values": [[1700000000, "42"]]
						}
					]
				}
			}`),
			want: []Observation{
				{
					MetricName:       initialRollingOutMetric,
					ClusterNamespace: "clusters",
					Condition:        "InitialVersionRollout",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     42,
					ObservedAt:       time.Unix(1700000000, 0).UTC(),
				},
			},
		},
		{
			name: "fractional timestamp keeps sub-second precision",
			raw: []byte(`{
				"status": "success",
				"data": {
					"resultType": "matrix",
					"result": [
						{
							"metric": {
								"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
								"namespace": "clusters",
								"name": "public-a9258745dd"
							},
							"values": [[1700000000.25, "42"]]
						}
					]
				}
			}`),
			want: []Observation{
				{
					MetricName:       waitingInitialAvailabilityMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "public-a9258745dd",
					Variant:          "public",
					Condition:        "Available",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     42,
					ObservedAt:       time.Unix(1700000000, 250000000).UTC(),
				},
			},
		},
		{
			name: "tied maximum keeps earliest sample timestamp",
			raw: []byte(`{
				"status": "success",
				"data": {
					"resultType": "matrix",
					"result": [
						{
							"metric": {
								"__name__": "hypershift_cluster_deleting_duration_seconds",
								"namespace": "clusters",
								"name": "public-a9258745dd"
							},
							"values": [[1700000000, "100"], [1700000060, "100"]]
						}
					]
				}
			}`),
			want: []Observation{
				{
					MetricName:       deletingMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "public-a9258745dd",
					Variant:          "public",
					Condition:        "Deleting",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     100,
					ObservedAt:       time.Unix(1700000000, 0).UTC(),
				},
			},
		},
		{
			name:        "invalid JSON returns an error",
			raw:         []byte(`{"status": "success", "data": {`),
			wantErr:     true,
			errContains: "decode query_range response",
		},
		{
			name:        "empty input returns an error",
			raw:         []byte{},
			wantErr:     true,
			errContains: "decode query_range response",
		},
		{
			name:        "Prometheus error status is surfaced",
			raw:         []byte(`{"status": "error", "error": "bad_data: invalid parameter"}`),
			wantErr:     true,
			errContains: "bad_data",
		},
		{
			name:    "corrupt gzip stream returns an error",
			raw:     []byte{0x1f, 0x8b, 0x00, 0x00, 0x00},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Parse() error = nil, want error")
				}
				if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("Parse() error = %q, want it to contain %q", err, tc.errContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse() unexpected error: %v", err)
			}
			assertObservations(t, got, tc.want)
		})
	}
}

func TestParsePrefersExportedNamespace(t *testing.T) {
	raw := []byte(`{
		"status": "success",
		"data": {
			"resultType": "matrix",
			"result": [
				{
					"metric": {
						"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
						"exported_namespace": "clusters",
						"namespace": "hypershift",
						"name": "public-a9258745dd"
					},
					"values": [[1700000000, "90"]]
				}
			]
		}
	}`)

	got, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("Parse() returned %d observations, want 1", len(got))
	}
	if got[0].ClusterNamespace != "clusters" {
		t.Errorf("ClusterNamespace = %q, want clusters (exported_namespace overrides namespace)", got[0].ClusterNamespace)
	}
}

func TestParseFallsBackToNamespaceLabel(t *testing.T) {
	raw := []byte(`{
		"status": "success",
		"data": {
			"resultType": "matrix",
			"result": [
				{
					"metric": {
						"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
						"namespace": "clusters",
						"name": "public-a9258745dd"
					},
					"values": [[1700000000, "90"]]
				}
			]
		}
	}`)

	got, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse() unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("Parse() returned %d observations, want 1", len(got))
	}
	if got[0].ClusterNamespace != "clusters" {
		t.Errorf("ClusterNamespace = %q, want clusters (namespace fallback)", got[0].ClusterNamespace)
	}
}

func TestParseDeduplicatesReplicas(t *testing.T) {
	const (
		lowValue  = "200"
		highValue = "300"
		lowAt     = 1700000060
		highAt    = 1700000120
	)

	series := func(value string, at int) string {
		return fmt.Sprintf(`{
			"metric": {
				"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds",
				"exported_namespace": "clusters",
				"namespace": "hypershift",
				"name": "public-a9258745dd",
				"pod": "hypershift-operator-%d"
			},
			"values": [[%d, %q]]
		}`, at, at, value)
	}

	tests := []struct {
		name  string
		first string
		last  string
	}{
		{name: "higher value first", first: series(highValue, highAt), last: series(lowValue, lowAt)},
		{name: "higher value second", first: series(lowValue, lowAt), last: series(highValue, highAt)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{
				"status": "success",
				"data": {
					"resultType": "matrix",
					"result": [` + tc.first + `,` + tc.last + `]
				}
			}`)

			got, err := Parse(raw)
			if err != nil {
				t.Fatalf("Parse() unexpected error: %v", err)
			}
			want := []Observation{
				{
					MetricName:       waitingInitialAvailabilityMetric,
					ClusterNamespace: "clusters",
					ClusterName:      "public-a9258745dd",
					Variant:          "public",
					Condition:        "Available",
					ResourceKind:     "HostedCluster",
					ValueSeconds:     300,
					ObservedAt:       time.Unix(highAt, 0).UTC(),
				},
			}
			assertObservations(t, got, want)
		})
	}
}

func assertObservations(t *testing.T, got, want []Observation) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Parse() returned %d observations, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.MetricName != w.MetricName {
			t.Errorf("observation[%d].MetricName = %q, want %q", i, g.MetricName, w.MetricName)
		}
		if g.ClusterNamespace != w.ClusterNamespace {
			t.Errorf("observation[%d].ClusterNamespace = %q, want %q", i, g.ClusterNamespace, w.ClusterNamespace)
		}
		if g.ClusterName != w.ClusterName {
			t.Errorf("observation[%d].ClusterName = %q, want %q", i, g.ClusterName, w.ClusterName)
		}
		if g.Variant != w.Variant {
			t.Errorf("observation[%d].Variant = %q, want %q", i, g.Variant, w.Variant)
		}
		if g.Condition != w.Condition {
			t.Errorf("observation[%d].Condition = %q, want %q", i, g.Condition, w.Condition)
		}
		if g.ResourceKind != w.ResourceKind {
			t.Errorf("observation[%d].ResourceKind = %q, want %q", i, g.ResourceKind, w.ResourceKind)
		}
		if g.ValueSeconds != w.ValueSeconds {
			t.Errorf("observation[%d].ValueSeconds = %v, want %v", i, g.ValueSeconds, w.ValueSeconds)
		}
		if !g.ObservedAt.Equal(w.ObservedAt) {
			t.Errorf("observation[%d].ObservedAt = %v, want %v", i, g.ObservedAt, w.ObservedAt)
		}
	}
}

func gzipJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// histSeries renders one transition histogram series for the given family and
// suffix. le and value are strings so "+Inf" and numeric values share a path.
func histSeries(family, condition, pod, le, value string, at int) string {
	leLabel := ""
	if le != "" {
		leLabel = fmt.Sprintf(`"le": %q,`, le)
	}
	return fmt.Sprintf(`{
		"metric": {
			"__name__": %q,
			"condition": %q,
			"pod": %q,
			%s
			"exported_namespace": "clusters"
		},
		"values": [[%d, %q]]
	}`, family, condition, pod, leLabel, at, value)
}

func queryRangeJSON(series ...string) []byte {
	return []byte(`{
		"status": "success",
		"data": {"resultType": "matrix", "result": [` + strings.Join(series, ",") + `]}
	}`)
}

func TestParseDumpExtractsObservationsAndHistograms(t *testing.T) {
	raw := queryRangeJSON(
		// A tracked gauge still lands in Observations.
		`{
			"metric": {"__name__": "hypershift_cluster_waiting_initial_availability_duration_seconds", "exported_namespace": "clusters", "name": "public-abc"},
			"values": [[1700000000, "120"]]
		}`,
		histSeries(hostedClusterTransitionMetric+"_bucket", "Available", "op-0", "300", "1", 1700000000),
		histSeries(hostedClusterTransitionMetric+"_bucket", "Available", "op-0", "600", "3", 1700000000),
		histSeries(hostedClusterTransitionMetric+"_bucket", "Available", "op-0", "+Inf", "4", 1700000000),
		histSeries(hostedClusterTransitionMetric+"_count", "Available", "op-0", "", "4", 1700000000),
		histSeries(hostedClusterTransitionMetric+"_sum", "Available", "op-0", "", "900", 1700000000),
		histSeries(nodepoolTransitionMetric+"_bucket", "Ready", "op-0", "1200", "2", 1700000500),
		histSeries(nodepoolTransitionMetric+"_bucket", "Ready", "op-0", "+Inf", "2", 1700000500),
		histSeries(nodepoolTransitionMetric+"_count", "Ready", "op-0", "", "2", 1700000500),
		histSeries(nodepoolTransitionMetric+"_sum", "Ready", "op-0", "", "400", 1700000500),
	)

	dump, err := ParseDump(raw)
	if err != nil {
		t.Fatalf("ParseDump() error: %v", err)
	}
	if len(dump.Observations) != 1 {
		t.Fatalf("got %d observations, want 1", len(dump.Observations))
	}
	if len(dump.Histograms) != 2 {
		t.Fatalf("got %d histograms, want 2: %+v", len(dump.Histograms), dump.Histograms)
	}

	hc := dump.Histograms[0]
	if hc.MetricName != hostedClusterTransitionMetric || hc.ResourceKind != "HostedCluster" || hc.Condition != "Available" {
		t.Errorf("hc identity = %q/%q/%q", hc.MetricName, hc.ResourceKind, hc.Condition)
	}
	if hc.SampleCount != 4 || hc.SampleSum != 900 {
		t.Errorf("hc count/sum = %d/%v, want 4/900", hc.SampleCount, hc.SampleSum)
	}
	wantBuckets := []HistogramBucket{{LE: 300, Count: 1}, {LE: 600, Count: 3}}
	if len(hc.Buckets) != len(wantBuckets) {
		t.Fatalf("hc buckets = %+v, want %+v", hc.Buckets, wantBuckets)
	}
	for i, w := range wantBuckets {
		if hc.Buckets[i] != w {
			t.Errorf("hc bucket[%d] = %+v, want %+v", i, hc.Buckets[i], w)
		}
	}
	if want := time.Unix(1700000000, 0).UTC(); !hc.ObservedAt.Equal(want) {
		t.Errorf("hc ObservedAt = %v, want %v", hc.ObservedAt, want)
	}

	np := dump.Histograms[1]
	if np.MetricName != nodepoolTransitionMetric || np.ResourceKind != "NodePool" || np.Condition != "Ready" {
		t.Errorf("np identity = %q/%q/%q", np.MetricName, np.ResourceKind, np.Condition)
	}
	if np.SampleCount != 2 || np.SampleSum != 400 {
		t.Errorf("np count/sum = %d/%v, want 2/400", np.SampleCount, np.SampleSum)
	}
	if len(np.Buckets) != 1 || np.Buckets[0] != (HistogramBucket{LE: 1200, Count: 2}) {
		t.Errorf("np buckets = %+v", np.Buckets)
	}
}

func TestParseDumpSelectsOnePodPerGroup(t *testing.T) {
	pod := func(podName string, count, sum string) []string {
		return []string{
			histSeries(hostedClusterTransitionMetric+"_bucket", "Available", podName, "600", count, 1700000000),
			histSeries(hostedClusterTransitionMetric+"_bucket", "Available", podName, "+Inf", count, 1700000000),
			histSeries(hostedClusterTransitionMetric+"_count", "Available", podName, "", count, 1700000000),
			histSeries(hostedClusterTransitionMetric+"_sum", "Available", podName, "", sum, 1700000000),
		}
	}

	tests := []struct {
		name      string
		series    []string
		wantCount uint64
	}{
		{
			name:      "higher sample count wins",
			series:    append(pod("op-a", "2", "900"), pod("op-b", "3", "300")...),
			wantCount: 3,
		},
		{
			name:      "tie on count uses higher sum",
			series:    append(pod("op-a", "3", "500"), pod("op-b", "3", "300")...),
			wantCount: 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dump, err := ParseDump(queryRangeJSON(tc.series...))
			if err != nil {
				t.Fatalf("ParseDump() error: %v", err)
			}
			if len(dump.Histograms) != 1 {
				t.Fatalf("got %d histograms, want exactly 1 (replicas collapse)", len(dump.Histograms))
			}
			if dump.Histograms[0].SampleCount != tc.wantCount {
				t.Fatalf("SampleCount = %d, want %d", dump.Histograms[0].SampleCount, tc.wantCount)
			}
		})
	}
}

func TestBetterSnapshotLexTiebreak(t *testing.T) {
	mk := func(pod string) histSnapshot {
		return histSnapshot{pod: pod, hist: Histogram{SampleCount: 5, SampleSum: 100}}
	}
	if !betterSnapshot(mk("a-0"), mk("z-0")) {
		t.Error("lexicographically smaller pod should win an exact tie")
	}
	if betterSnapshot(mk("z-0"), mk("a-0")) {
		t.Error("lexicographically larger pod should not win an exact tie")
	}
}

func TestParseDumpInfBucketFallbackCount(t *testing.T) {
	raw := queryRangeJSON(
		histSeries(hostedClusterTransitionMetric+"_bucket", "Available", "op-0", "600", "7", 1700000000),
		histSeries(hostedClusterTransitionMetric+"_bucket", "Available", "op-0", "+Inf", "9", 1700000000),
	)
	dump, err := ParseDump(raw)
	if err != nil {
		t.Fatalf("ParseDump() error: %v", err)
	}
	if len(dump.Histograms) != 1 {
		t.Fatalf("got %d histograms, want 1", len(dump.Histograms))
	}
	if dump.Histograms[0].SampleCount != 9 {
		t.Errorf("SampleCount = %d, want 9 from +Inf fallback", dump.Histograms[0].SampleCount)
	}
}

func TestParseDumpSkipsEmptyConditionAndZeroCount(t *testing.T) {
	raw := queryRangeJSON(
		histSeries(hostedClusterTransitionMetric+"_bucket", "", "op-0", "600", "5", 1700000000),
		histSeries(hostedClusterTransitionMetric+"_bucket", "Available", "op-0", "600", "0", 1700000000),
		histSeries(hostedClusterTransitionMetric+"_count", "Available", "op-0", "", "0", 1700000000),
	)
	dump, err := ParseDump(raw)
	if err != nil {
		t.Fatalf("ParseDump() error: %v", err)
	}
	if len(dump.Histograms) != 0 {
		t.Fatalf("got %d histograms, want 0: %+v", len(dump.Histograms), dump.Histograms)
	}
}

func TestMergeHistogramsMixedBucketBounds(t *testing.T) {
	pre := Histogram{
		SampleCount: 10, SampleSum: 1000,
		Buckets: []HistogramBucket{{LE: 100, Count: 2}, {LE: 300, Count: 6}, {LE: 600, Count: 9}},
	}
	postA := Histogram{
		SampleCount: 4, SampleSum: 500,
		Buckets: []HistogramBucket{
			{LE: 100, Count: 1}, {LE: 300, Count: 2}, {LE: 600, Count: 3},
			{LE: 1200, Count: 4}, {LE: 2400, Count: 4},
		},
	}
	postB := Histogram{
		SampleCount: 6, SampleSum: 900,
		Buckets: []HistogramBucket{
			{LE: 100, Count: 2}, {LE: 300, Count: 4}, {LE: 600, Count: 5},
			{LE: 1200, Count: 6}, {LE: 2400, Count: 6},
		},
	}

	got := MergeHistograms([]Histogram{pre, postA, postB})
	// Only the two post-#10507 snapshots (widest schema, maxLE 2400) count.
	if got.SampleCount != 10 {
		t.Errorf("SampleCount = %d, want 10", got.SampleCount)
	}
	if got.SampleSum != 1400 {
		t.Errorf("SampleSum = %v, want 1400", got.SampleSum)
	}
	if got.Builds != 2 {
		t.Errorf("Builds = %d, want 2", got.Builds)
	}
	want := []HistogramBucket{
		{LE: 100, Count: 3}, {LE: 300, Count: 6}, {LE: 600, Count: 8},
		{LE: 1200, Count: 10}, {LE: 2400, Count: 10},
	}
	if len(got.Buckets) != len(want) {
		t.Fatalf("buckets = %+v, want %+v", got.Buckets, want)
	}
	for i, w := range want {
		if got.Buckets[i] != w {
			t.Errorf("bucket[%d] = %+v, want %+v", i, got.Buckets[i], w)
		}
	}
}

func TestMergeHistogramsPreOnlyUses600s(t *testing.T) {
	a := Histogram{SampleCount: 10, SampleSum: 1000,
		Buckets: []HistogramBucket{{LE: 100, Count: 2}, {LE: 300, Count: 6}, {LE: 600, Count: 9}}}
	b := Histogram{SampleCount: 4, SampleSum: 400,
		Buckets: []HistogramBucket{{LE: 100, Count: 1}, {LE: 300, Count: 2}, {LE: 600, Count: 3}}}

	got := MergeHistograms([]Histogram{a, b})
	if got.Builds != 2 {
		t.Errorf("Builds = %d, want 2", got.Builds)
	}
	if got.SampleCount != 14 {
		t.Errorf("SampleCount = %d, want 14", got.SampleCount)
	}
	if got.SampleSum != 1400 {
		t.Errorf("SampleSum = %v, want 1400", got.SampleSum)
	}
	want := []HistogramBucket{{LE: 100, Count: 3}, {LE: 300, Count: 8}, {LE: 600, Count: 12}}
	if len(got.Buckets) != len(want) {
		t.Fatalf("buckets = %+v, want %+v", got.Buckets, want)
	}
	for i, w := range want {
		if got.Buckets[i] != w {
			t.Errorf("bucket[%d] = %+v, want %+v", i, got.Buckets[i], w)
		}
	}
}

func TestMergeHistogramsUsesAllBucketsWhenPostOnly(t *testing.T) {
	a := Histogram{SampleCount: 3, SampleSum: 100, Buckets: []HistogramBucket{{LE: 600, Count: 2}, {LE: 2400, Count: 3}}}
	b := Histogram{SampleCount: 2, SampleSum: 50, Buckets: []HistogramBucket{{LE: 600, Count: 1}, {LE: 2400, Count: 2}}}

	got := MergeHistograms([]Histogram{a, b})
	if got.SampleCount != 5 {
		t.Errorf("SampleCount = %d, want 5", got.SampleCount)
	}
	if got.Builds != 2 {
		t.Errorf("Builds = %d, want 2", got.Builds)
	}
	want := []HistogramBucket{{LE: 600, Count: 3}, {LE: 2400, Count: 5}}
	if len(got.Buckets) != len(want) {
		t.Fatalf("buckets = %+v, want %+v", got.Buckets, want)
	}
	for i, w := range want {
		if got.Buckets[i] != w {
			t.Errorf("bucket[%d] = %+v, want %+v", i, got.Buckets[i], w)
		}
	}
}

func TestMergeHistogramsSkipsEmptyBuilds(t *testing.T) {
	real := Histogram{SampleCount: 2, SampleSum: 10, Buckets: []HistogramBucket{{LE: 600, Count: 2}}}
	empty := Histogram{SampleCount: 0, SampleSum: 0}
	got := MergeHistograms([]Histogram{real, empty})
	if got.SampleCount != 2 {
		t.Errorf("SampleCount = %d, want 2", got.SampleCount)
	}
	if got.Builds != 1 {
		t.Errorf("Builds = %d, want 1", got.Builds)
	}
	if len(got.Buckets) != 1 || got.Buckets[0] != (HistogramBucket{LE: 600, Count: 2}) {
		t.Errorf("buckets = %+v", got.Buckets)
	}
}

func TestMergeHistogramsNoBucketsPreservesTotals(t *testing.T) {
	a := Histogram{SampleCount: 3, SampleSum: 30}
	b := Histogram{SampleCount: 5, SampleSum: 70}
	c := Histogram{SampleCount: 0, SampleSum: 0}

	got := MergeHistograms([]Histogram{a, b, c})
	if got.Buckets != nil {
		t.Errorf("Buckets = %+v, want nil", got.Buckets)
	}
	if got.SampleCount != 8 {
		t.Errorf("SampleCount = %d, want 8", got.SampleCount)
	}
	if got.SampleSum != 100 {
		t.Errorf("SampleSum = %v, want 100", got.SampleSum)
	}
	if got.Builds != 2 {
		t.Errorf("Builds = %d, want 2", got.Builds)
	}
}

func TestHistogramQuantile(t *testing.T) {
	buckets := []HistogramBucket{{LE: 100, Count: 50}, {LE: 600, Count: 90}}

	tests := []struct {
		name       string
		q          float64
		buckets    []HistogramBucket
		totalCount uint64
		want       float64
		wantOK     bool
	}{
		{name: "interpolate median", q: 0.50, buckets: buckets, totalCount: 100, want: 100, wantOK: true},
		{name: "interpolate p95", q: 0.95, buckets: buckets, totalCount: 100,
			// rank=95, in [90,100] overflow -> clamp to 600.
			want: 600, wantOK: true},
		{name: "q0 returns first bound", q: 0, buckets: buckets, totalCount: 100, want: 0, wantOK: true},
		{name: "q1 clamps to highest finite", q: 1, buckets: buckets, totalCount: 100, want: 600, wantOK: true},
		{name: "rank beyond finite falls in +Inf", q: 0.99, buckets: buckets, totalCount: 100, want: 600, wantOK: true},
		{name: "zero total count", q: 0.5, buckets: buckets, totalCount: 0, wantOK: false},
		{name: "empty buckets", q: 0.5, buckets: nil, totalCount: 10, wantOK: false},
		{name: "q below range", q: -0.1, buckets: buckets, totalCount: 10, wantOK: false},
		{name: "q above range", q: 1.1, buckets: buckets, totalCount: 10, wantOK: false},
		{name: "equal adjacent counts", q: 0.5, buckets: []HistogramBucket{{LE: 100, Count: 5}, {LE: 200, Count: 5}}, totalCount: 10, want: 100, wantOK: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := HistogramQuantile(tc.q, tc.buckets, tc.totalCount)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && got != tc.want {
				t.Errorf("value = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadCapped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limit   int64
		body    string
		wantErr bool
	}{
		{name: "under limit", limit: 8, body: "abc"},
		{name: "exactly at limit", limit: 3, body: "abc"},
		{name: "over limit", limit: 3, body: "abcd", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readCapped(strings.NewReader(tc.body), tc.limit)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("readCapped() = %q, want error", got)
				}
				if !errors.Is(err, errDumpTooLarge) {
					t.Errorf("err = %v, want errDumpTooLarge", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("readCapped() error = %v", err)
			}
			if string(got) != tc.body {
				t.Errorf("readCapped() = %q, want %q", got, tc.body)
			}
		})
	}
}
