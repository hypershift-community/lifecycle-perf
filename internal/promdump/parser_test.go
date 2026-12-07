package promdump

import (
	"bytes"
	"compress/gzip"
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
