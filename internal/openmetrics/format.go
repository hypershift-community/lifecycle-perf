// Package openmetrics synthesizes OpenMetrics 1.0 exposition text from
// lifecycle milestone samples stored by the scraper.
//
// The emitted text is compatible with
// `promtool tsdb create-blocks-from openmetrics`.
package openmetrics

import (
	"cmp"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/bryan-cox/hypershift-lifecycle-perf/internal/store"
)

const (
	gaugeMetricName = "hypershift_ci_lifecycle_transition_seconds"
	gaugeHelp       = "Synthesized HostedCluster/NodePool transition durations from CI GCS artifacts."

	eofLine = "# EOF\n"
)

// histogramBuckets are the finite upper bounds, in seconds, of the synthesized
// transition histograms. The implicit +Inf bucket is appended at write time.
var histogramBuckets = []float64{
	5, 10, 20, 30, 60, 90, 120, 180, 240, 300, 360, 480, 600, 720, 900, 1200, 1500, 1800, 2400,
}

// histogramFamilies describes the histogram families synthesized by grouping
// samples on their source Prometheus metric name.
var histogramFamilies = []struct {
	name string
	help string
}{
	{"hypershift_hosted_cluster_transition_seconds", "Synthesized HostedCluster transition durations from CI GCS artifacts."},
	{"hypershift_nodepools_transition_seconds", "Synthesized NodePool transition durations from CI GCS artifacts."},
}

// labelValueEscaper escapes the three characters the OpenMetrics text format
// requires to be escaped inside label values.
var labelValueEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

type label struct {
	name  string
	value string
}

// Write writes samples as OpenMetrics 1.0 text.
func Write(w io.Writer, samples []store.OpenMetricsSample) error {
	_, err := io.WriteString(w, Format(samples))
	return err
}

// Format renders samples as OpenMetrics 1.0 text, terminated by "# EOF\n".
func Format(samples []store.OpenMetricsSample) string {
	var b strings.Builder
	writeGauge(&b, samples)
	for _, family := range histogramFamilies {
		writeHistogram(&b, family.name, family.help, samples)
	}
	b.WriteString(eofLine)
	return b.String()
}

// writeGauge emits the raw per-milestone transition gauge.
func writeGauge(b *strings.Builder, samples []store.OpenMetricsSample) {
	writeFamilyHeader(b, gaugeMetricName, "gauge", gaugeHelp)
	for _, s := range sortedSamples(samples) {
		labels := []label{
			{"source_metric", s.PromMetricName},
			{"platform", s.Platform},
			{"job", s.JobName},
			{"variant", s.Variant},
			{"resource_kind", s.ResourceKind},
			{"condition", s.Milestone},
			{"build_id", s.BuildID},
		}
		writeSample(b, gaugeMetricName, labels, formatSeconds(s.DurationSeconds), strconv.FormatInt(s.TransitionTime.Unix(), 10))
	}
}

// sortedSamples returns a deterministically ordered copy of samples so that
// repeated exports produce byte-identical output regardless of input order.
func sortedSamples(samples []store.OpenMetricsSample) []store.OpenMetricsSample {
	sorted := slices.Clone(samples)
	slices.SortFunc(sorted, func(a, b store.OpenMetricsSample) int {
		return cmp.Or(
			a.TransitionTime.Compare(b.TransitionTime),
			strings.Compare(a.PromMetricName, b.PromMetricName),
			strings.Compare(a.Platform, b.Platform),
			strings.Compare(a.JobName, b.JobName),
			strings.Compare(a.Variant, b.Variant),
			strings.Compare(a.ResourceKind, b.ResourceKind),
			strings.Compare(a.Milestone, b.Milestone),
			strings.Compare(a.BuildID, b.BuildID),
			strings.Compare(a.ClusterName, b.ClusterName),
			cmp.Compare(a.DurationSeconds, b.DurationSeconds),
		)
	})
	return sorted
}

// writeHistogram emits one synthesized histogram family. Samples from other
// source metrics are ignored; the family is omitted entirely when it has no
// samples.
func writeHistogram(b *strings.Builder, metricName, help string, samples []store.OpenMetricsSample) {
	groups := groupSamples(metricName, samples)
	if len(groups) == 0 {
		return
	}
	writeFamilyHeader(b, metricName, "histogram", help)
	for _, key := range sortedGroupKeys(groups) {
		writeHistogramGroup(b, metricName, key, groups[key])
	}
}

type groupKey struct {
	platform  string
	variant   string
	condition string
}

// histogramGroup accumulates one labeled histogram series.
type histogramGroup struct {
	// buckets holds non-cumulative observations; the final element is the
	// +Inf overflow bucket.
	buckets []uint64
	sum     float64
}

func newHistogramGroup() *histogramGroup {
	return &histogramGroup{buckets: make([]uint64, len(histogramBuckets)+1)}
}

// observe records one duration. histogramBuckets must stay sorted ascending.
func (g *histogramGroup) observe(seconds float64) {
	// The first bucket whose upper bound is >= seconds; len(histogramBuckets)
	// selects the +Inf overflow bucket.
	g.buckets[sort.SearchFloat64s(histogramBuckets, seconds)]++
	g.sum += seconds
}

func groupSamples(metricName string, samples []store.OpenMetricsSample) map[groupKey]*histogramGroup {
	groups := make(map[groupKey]*histogramGroup)
	for _, s := range samples {
		if s.PromMetricName != metricName {
			continue
		}
		key := groupKey{platform: s.Platform, variant: s.Variant, condition: s.Milestone}
		g, ok := groups[key]
		if !ok {
			g = newHistogramGroup()
			groups[key] = g
		}
		g.observe(s.DurationSeconds)
	}
	return groups
}

func sortedGroupKeys(groups map[groupKey]*histogramGroup) []groupKey {
	keys := make([]groupKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b groupKey) int {
		return cmp.Or(
			strings.Compare(a.platform, b.platform),
			strings.Compare(a.variant, b.variant),
			strings.Compare(a.condition, b.condition),
		)
	})
	return keys
}

func writeHistogramGroup(b *strings.Builder, metricName string, key groupKey, g *histogramGroup) {
	base := []label{
		{"platform", key.platform},
		{"variant", key.variant},
		{"condition", key.condition},
	}
	var cumulative uint64
	for i, bound := range histogramBuckets {
		cumulative += g.buckets[i]
		writeSample(b, metricName+"_bucket", withLE(base, formatBucket(bound)), strconv.FormatUint(cumulative, 10), "")
	}
	cumulative += g.buckets[len(histogramBuckets)]
	writeSample(b, metricName+"_bucket", withLE(base, "+Inf"), strconv.FormatUint(cumulative, 10), "")
	writeSample(b, metricName+"_sum", base, formatSeconds(g.sum), "")
	writeSample(b, metricName+"_count", base, strconv.FormatUint(cumulative, 10), "")
}

// withLE returns labels extended with an le bucket bound, without aliasing the
// caller's slice.
func withLE(labels []label, le string) []label {
	withBucket := make([]label, len(labels)+1)
	copy(withBucket, labels)
	withBucket[len(labels)] = label{"le", le}
	return withBucket
}

func writeFamilyHeader(b *strings.Builder, name, metricType, help string) {
	b.WriteString("# TYPE ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(metricType)
	b.WriteString("\n# UNIT ")
	b.WriteString(name)
	b.WriteString(" seconds\n# HELP ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(help)
	b.WriteByte('\n')
}

// writeSample writes a single sample line. An empty timestamp omits it.
func writeSample(b *strings.Builder, name string, labels []label, value, timestamp string) {
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(l.name)
			b.WriteString(`="`)
			b.WriteString(labelValueEscaper.Replace(l.value))
			b.WriteByte('"')
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(value)
	if timestamp != "" {
		b.WriteByte(' ')
		b.WriteString(timestamp)
	}
	b.WriteByte('\n')
}

func formatSeconds(seconds float64) string {
	return strconv.FormatFloat(seconds, 'f', 3, 64)
}

func formatBucket(bound float64) string {
	return strconv.FormatFloat(bound, 'g', -1, 64)
}
