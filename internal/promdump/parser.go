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
	"sort"
	"strconv"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/parser"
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

// Dump is one parsed hypershift-metrics.json export: the transient gauges plus
// the transition histograms it carries.
type Dump struct {
	Observations []Observation
	Histograms   []Histogram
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
// skipped. It is a thin wrapper over ParseDump that discards histograms.
func Parse(raw []byte) ([]Observation, error) {
	dump, err := ParseDump(raw)
	if err != nil {
		return nil, err
	}
	return dump.Observations, nil
}

// ParseDump decodes a Prometheus /api/v1/query_range response once and returns
// both the tracked transient gauges and the lifecycle transition histograms it
// carries. Raw JSON and gzip-compressed JSON are both accepted.
func ParseDump(raw []byte) (Dump, error) {
	decoded, err := maybeGunzip(raw)
	if err != nil {
		return Dump{}, err
	}

	var resp queryRangeResponse
	if err := json.Unmarshal(decoded, &resp); err != nil {
		return Dump{}, fmt.Errorf("promdump: decode query_range response: %w", err)
	}
	if resp.Status == "error" {
		return Dump{}, fmt.Errorf("promdump: prometheus returned an error: %s", resp.Error)
	}

	observations := make([]Observation, 0, len(resp.Data.Result))
	for _, series := range resp.Data.Result {
		if obs, ok := observationFromSeries(series); ok {
			observations = append(observations, obs)
		}
	}
	return Dump{
		Observations: dedupeObservations(observations),
		Histograms:   histogramsFromResult(resp.Data.Result),
	}, nil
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

// maxDecompressedBytes caps the inflated size of one dump. Real exports are a
// few MiB; the bound keeps a gzip bomb from exhausting memory.
const maxDecompressedBytes = 256 << 20 // 256 MiB

var errDumpTooLarge = fmt.Errorf("decompressed dump exceeds %d byte limit", maxDecompressedBytes)

// readCapped reads at most limit bytes from r, failing when the source holds
// more so a truncated dump is never parsed as whole.
func readCapped(r io.Reader, limit int64) ([]byte, error) {
	decoded, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(decoded)) > limit {
		return nil, errDumpTooLarge
	}
	return decoded, nil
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
	defer func() { _ = zr.Close() }()

	decoded, err := readCapped(zr, maxDecompressedBytes)
	if err != nil {
		return nil, fmt.Errorf("promdump: decompress gzip stream: %w", err)
	}
	return decoded, nil
}

// Tracked lifecycle transition histogram families (CNTRLPLANE-5188).
const (
	hostedClusterTransitionMetric = "hypershift_hosted_cluster_transition_seconds"
	nodepoolTransitionMetric      = "hypershift_nodepools_transition_seconds"

	nodepoolKind = "NodePool"
)

var transitionHistograms = map[string]string{
	hostedClusterTransitionMetric: hostedClusterKind,
	nodepoolTransitionMetric:      nodepoolKind,
}

// histogramSuffixes are the query_range series suffixes that make up a
// histogram family. The bare family name drives Prometheus' grouping but holds
// no usable samples, so it is ignored.
const (
	bucketSuffix = "_bucket"
	countSuffix  = "_count"
	sumSuffix    = "_sum"
)

// histPart is one series' winning sample: the maximum finite non-negative value
// over the range and its timestamp.
type histPart struct {
	value float64
	at    time.Time
}

// podAccumulator gathers the bucket/count/sum series for one
// (family, condition, pod) triple. Replicas observe the same clusters
// independently, so series are never summed across pods.
type podAccumulator struct {
	family       string
	resourceKind string
	condition    string
	pod          string

	finite map[float64]histPart
	inf    *histPart
	count  *histPart
	sum    *histPart
}

// histSnapshot is one pod's assembled histogram plus the pod name used for the
// deterministic tie-break.
type histSnapshot struct {
	pod  string
	hist Histogram
}

// histKey groups histogram series by (family, condition, pod).
type histKey struct {
	family    string
	condition string
	pod       string
}

// histGroupKey selects the winning pod per (family, condition).
type histGroupKey struct {
	family    string
	condition string
}

// histogramsFromResult extracts every tracked transition histogram from the
// query_range result, collapsing duplicate replicas to a single best pod per
// (family, condition).
func histogramsFromResult(result []matrixSeries) []Histogram {
	accumulators := make(map[histKey]*podAccumulator)
	for _, series := range result {
		family, resourceKind, suffix, tracked := histogramSeriesKind(series.Metric["__name__"])
		if !tracked {
			continue
		}
		condition := series.Metric["condition"]
		if condition == "" {
			continue
		}
		value, at, ok := maxNonNegativeSample(series.Values)
		if !ok {
			continue
		}

		key := histKey{family: family, condition: condition, pod: series.Metric["pod"]}
		acc := accumulators[key]
		if acc == nil {
			acc = &podAccumulator{
				family:       family,
				resourceKind: resourceKind,
				condition:    condition,
				pod:          key.pod,
				finite:       make(map[float64]histPart),
			}
			accumulators[key] = acc
		}

		part := histPart{value: value, at: at}
		switch suffix {
		case bucketSuffix:
			le, err := strconv.ParseFloat(series.Metric["le"], 64)
			if err != nil {
				continue
			}
			if math.IsInf(le, 1) {
				acc.inf = &part
				continue
			}
			if math.IsNaN(le) {
				continue
			}
			acc.finite[le] = part
		case countSuffix:
			acc.count = &part
		case sumSuffix:
			acc.sum = &part
		}
	}

	// Assemble one snapshot per pod, then keep the best pod per group.
	winners := make(map[histGroupKey]histSnapshot)
	for _, acc := range accumulators {
		snap, ok := acc.snapshot()
		if !ok {
			continue
		}
		group := histGroupKey{family: acc.family, condition: acc.condition}
		if current, seen := winners[group]; !seen || betterSnapshot(snap, current) {
			winners[group] = snap
		}
	}

	histograms := make([]Histogram, 0, len(winners))
	for _, snap := range winners {
		histograms = append(histograms, snap.hist)
	}
	sort.Slice(histograms, func(i, j int) bool {
		if histograms[i].MetricName != histograms[j].MetricName {
			return histograms[i].MetricName < histograms[j].MetricName
		}
		return histograms[i].Condition < histograms[j].Condition
	})
	return histograms
}

// histogramSeriesKind resolves a series name to its tracked family, resource
// kind and bucket/count/sum suffix.
func histogramSeriesKind(name string) (family, resourceKind, suffix string, ok bool) {
	for familyName, kind := range transitionHistograms {
		for _, cand := range []string{bucketSuffix, countSuffix, sumSuffix} {
			if name == familyName+cand {
				return familyName, kind, cand, true
			}
		}
	}
	return "", "", "", false
}

// snapshot assembles the pod's histogram. SampleCount prefers the explicit
// _count series and falls back to the +Inf bucket; snapshots with no
// observation are dropped.
func (a *podAccumulator) snapshot() (histSnapshot, bool) {
	les := make([]float64, 0, len(a.finite))
	for le := range a.finite {
		les = append(les, le)
	}
	sort.Float64s(les)

	buckets := make([]HistogramBucket, 0, len(les))
	for _, le := range les {
		buckets = append(buckets, HistogramBucket{LE: le, Count: uint64(a.finite[le].value)})
	}

	var (
		sampleCount uint64
		observedAt  time.Time
	)
	switch {
	case a.count != nil:
		sampleCount = uint64(a.count.value)
		observedAt = a.count.at
	case a.inf != nil:
		sampleCount = uint64(a.inf.value)
		observedAt = a.inf.at
	case len(buckets) > 0:
		last := les[len(les)-1]
		sampleCount = uint64(a.finite[last].value)
		observedAt = a.finite[last].at
	default:
		return histSnapshot{}, false
	}
	if sampleCount == 0 {
		return histSnapshot{}, false
	}

	var sampleSum float64
	if a.sum != nil {
		sampleSum = a.sum.value
		if observedAt.IsZero() {
			observedAt = a.sum.at
		}
	}

	return histSnapshot{
		pod: a.pod,
		hist: Histogram{
			MetricName:   a.family,
			ResourceKind: a.resourceKind,
			Condition:    a.condition,
			SampleCount:  sampleCount,
			SampleSum:    sampleSum,
			Buckets:      buckets,
			ObservedAt:   observedAt,
		},
	}, true
}

// betterSnapshot reports whether candidate should win over current: higher
// SampleCount, then higher SampleSum, then lexicographically smaller pod.
func betterSnapshot(candidate, current histSnapshot) bool {
	if candidate.hist.SampleCount != current.hist.SampleCount {
		return candidate.hist.SampleCount > current.hist.SampleCount
	}
	if candidate.hist.SampleSum != current.hist.SampleSum {
		return candidate.hist.SampleSum > current.hist.SampleSum
	}
	return candidate.pod < current.pod
}

// maxNonNegativeSample returns the largest finite non-negative value in samples
// and the timestamp of its first occurrence. Empty, non-finite and negative
// values are ignored.
func maxNonNegativeSample(samples []sample) (float64, time.Time, bool) {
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
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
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
