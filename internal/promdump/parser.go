// Package promdump parses Prometheus HTTP API query_range responses exported
// from hypershift-dump-extra (CNTRLPLANE-5186) into normalized lifecycle
// observations.
package promdump

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"time"

	"github.com/bryan-cox/hypershift-lifecycle-perf/internal/parser"
)

// Observation is one lifecycle duration sampled from a Prometheus matrix
// series. ObservedAt is the UTC timestamp of the sample that held the maximum
// value.
type Observation struct {
	MetricName       string
	ClusterNamespace string
	ClusterName      string
	Variant          string
	Condition        string
	ResourceKind     string
	ValueSeconds     float64
	ObservedAt       time.Time
}

// Tracked transient per-cluster duration gauges.
const (
	waitingInitialAvailabilityMetric  = "hypershift_cluster_waiting_initial_availability_duration_seconds"
	initialRollingOutMetric           = "hypershift_cluster_initial_rolling_out_duration_seconds"
	deletingMetric                    = "hypershift_cluster_deleting_duration_seconds"
	guestCloudResourcesDeletingMetric = "hypershift_cluster_guest_cloud_resources_deleting_duration_seconds"

	hostedClusterKind = "HostedCluster"
)

// gaugeSpec maps a tracked metric to the lifecycle milestone it reports.
type gaugeSpec struct {
	condition    string
	resourceKind string
}

var transientGauges = map[string]gaugeSpec{
	waitingInitialAvailabilityMetric:  {condition: "Available", resourceKind: hostedClusterKind},
	initialRollingOutMetric:           {condition: "InitialVersionRollout", resourceKind: hostedClusterKind},
	deletingMetric:                    {condition: "Deleting", resourceKind: hostedClusterKind},
	guestCloudResourcesDeletingMetric: {condition: "CloudResourcesDestroyed", resourceKind: hostedClusterKind},
}

// Parse decodes a Prometheus /api/v1/query_range response and returns one
// Observation per tracked series, using the maximum value across all finite
// samples. Raw JSON and gzip-compressed JSON are both accepted; gzip is
// detected via its 0x1f 0x8b magic bytes. Series without a finite sample are
// skipped.
func Parse(raw []byte) ([]Observation, error) {
	decoded, err := maybeGunzip(raw)
	if err != nil {
		return nil, err
	}

	var resp queryRangeResponse
	if err := json.Unmarshal(decoded, &resp); err != nil {
		return nil, fmt.Errorf("promdump: decode query_range response: %w", err)
	}
	if resp.Status == "error" {
		return nil, fmt.Errorf("promdump: prometheus returned an error: %s", resp.Error)
	}

	var observations []Observation
	for _, series := range resp.Data.Result {
		if obs, ok := observationFromSeries(series); ok {
			observations = append(observations, obs)
		}
	}
	return dedupeObservations(observations), nil
}

// observationKey identifies the prom_observations UNIQUE constraint columns
// other than build_id: (metric_name, cluster_namespace, cluster_name,
// condition).
type observationKey struct {
	metricName       string
	clusterNamespace string
	clusterName      string
	condition        string
}

// dedupeObservations collapses duplicate observations that share an
// observationKey. The hypershift-operator runs multiple replicas, each scraping
// the same transient gauges at staggered intervals, so a cluster appears as
// several series with slightly different maxima. The larger value is closer to
// the true completion duration before the gauge cleared, so it wins. The
// surviving observation keeps the first-seen position to preserve deterministic
// ordering.
func dedupeObservations(observations []Observation) []Observation {
	if len(observations) == 0 {
		return observations
	}

	out := make([]Observation, 0, len(observations))
	slot := make(map[observationKey]int, len(observations))
	for _, obs := range observations {
		key := observationKey{
			metricName:       obs.MetricName,
			clusterNamespace: obs.ClusterNamespace,
			clusterName:      obs.ClusterName,
			condition:        obs.Condition,
		}
		if i, seen := slot[key]; seen {
			if obs.ValueSeconds > out[i].ValueSeconds {
				out[i] = obs
			}
			continue
		}
		slot[key] = len(out)
		out = append(out, obs)
	}
	return out
}

// queryRangeResponse is the envelope returned by /api/v1/query_range.
type queryRangeResponse struct {
	Status string         `json:"status"`
	Error  string         `json:"error"`
	Data   queryRangeData `json:"data"`
}

type queryRangeData struct {
	ResultType string         `json:"resultType"`
	Result     []matrixSeries `json:"result"`
}

type matrixSeries struct {
	Metric map[string]string `json:"metric"`
	Values []sample          `json:"values"`
}

// sample is one [timestamp, value] pair from a matrix series.
type sample struct {
	timestamp float64
	value     string
}

func (s *sample) UnmarshalJSON(data []byte) error {
	var pair [2]json.RawMessage
	if err := json.Unmarshal(data, &pair); err != nil {
		return fmt.Errorf("decode sample pair: %w", err)
	}
	if err := json.Unmarshal(pair[0], &s.timestamp); err != nil {
		return fmt.Errorf("decode sample timestamp: %w", err)
	}
	if err := json.Unmarshal(pair[1], &s.value); err != nil {
		return fmt.Errorf("decode sample value: %w", err)
	}
	return nil
}

// observationFromSeries converts a matrix series into an Observation when its
// metric is tracked and it holds at least one finite sample.
func observationFromSeries(series matrixSeries) (Observation, bool) {
	metricName := series.Metric["__name__"]
	spec, tracked := transientGauges[metricName]
	if !tracked {
		return Observation{}, false
	}

	value, observedAt, ok := maxSample(series.Values)
	if !ok {
		return Observation{}, false
	}

	obs := Observation{
		MetricName:       metricName,
		ClusterNamespace: clusterNamespace(series.Metric),
		ClusterName:      series.Metric["name"],
		Condition:        spec.condition,
		ResourceKind:     spec.resourceKind,
		ValueSeconds:     value,
		ObservedAt:       observedAt,
	}
	if obs.ClusterName != "" {
		obs.Variant = parser.NormalizeVariant(obs.ClusterName)
	}
	return obs, true
}

// clusterNamespace resolves the HostedCluster's namespace. OpenShift
// Prometheus scrapes with honor_labels: false, so the operator pod's own
// namespace lands in "namespace" while the HostedCluster namespace is
// relabeled into "exported_namespace". Prefer the exported value and fall back
// to the plain label for honor_labels: true sources and older fixtures.
func clusterNamespace(metric map[string]string) string {
	if ns := metric["exported_namespace"]; ns != "" {
		return ns
	}
	return metric["namespace"]
}

// maxSample returns the largest finite value in samples and the timestamp of
// its first occurrence. Empty and non-finite values are ignored.
func maxSample(samples []sample) (float64, time.Time, bool) {
	var (
		maxValue float64
		maxTime  time.Time
		found    bool
	)
	for _, s := range samples {
		if s.value == "" {
			continue
		}
		value, err := strconv.ParseFloat(s.value, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		if !found || value > maxValue {
			found = true
			maxValue = value
			maxTime = timeFromUnixSeconds(s.timestamp)
		}
	}
	return maxValue, maxTime, found
}

// timeFromUnixSeconds converts Prometheus' floating-point epoch seconds into a
// UTC time, preserving sub-second precision.
func timeFromUnixSeconds(sec float64) time.Time {
	whole := math.Trunc(sec)
	nanos := math.Round((sec - whole) * float64(time.Second))
	return time.Unix(int64(whole), int64(nanos)).UTC()
}

// maybeGunzip returns raw unchanged unless it starts with the gzip magic
// bytes, in which case it is decompressed.
func maybeGunzip(raw []byte) ([]byte, error) {
	if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
		return raw, nil
	}

	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("promdump: open gzip stream: %w", err)
	}
	defer zr.Close()

	decoded, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("promdump: decompress gzip stream: %w", err)
	}
	return decoded, nil
}
