package openmetrics

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bryan-cox/hypershift-lifecycle-perf/internal/store"
)

const (
	gaugeHeader = "# TYPE hypershift_ci_lifecycle_transition_seconds gauge\n" +
		"# UNIT hypershift_ci_lifecycle_transition_seconds seconds\n" +
		"# HELP hypershift_ci_lifecycle_transition_seconds Synthesized HostedCluster/NodePool transition durations from CI GCS artifacts.\n"
	hostedMetric   = "hypershift_hosted_cluster_transition_seconds"
	nodepoolMetric = "hypershift_nodepools_transition_seconds"
)

func TestFormatEmpty(t *testing.T) {
	want := gaugeHeader + "# EOF\n"

	if got := Format(nil); got != want {
		t.Fatalf("Format(nil) =\n%q\nwant\n%q", got, want)
	}
}

func TestFormatGaugeSample(t *testing.T) {
	samples := []store.OpenMetricsSample{{
		PromMetricName:  "custom_source_metric",
		Platform:        "aws",
		JobName:         "periodic-ci-hypershift",
		Variant:         "ci",
		ResourceKind:    "HostedCluster",
		Milestone:       "Available",
		BuildID:         "12345",
		DurationSeconds: 42.5,
		TransitionTime:  time.Unix(1_700_000_000, 0),
	}}

	want := gaugeHeader +
		`hypershift_ci_lifecycle_transition_seconds{source_metric="custom_source_metric",platform="aws",job="periodic-ci-hypershift",variant="ci",resource_kind="HostedCluster",condition="Available",build_id="12345"} 42.500 1700000000` + "\n" +
		"# EOF\n"

	if got := Format(samples); got != want {
		t.Fatalf("Format(samples) =\n%q\nwant\n%q", got, want)
	}
}

func TestFormatEscapesLabelValues(t *testing.T) {
	samples := []store.OpenMetricsSample{{
		PromMetricName:  `odd"metric\name`,
		Platform:        "line1\nline2",
		JobName:         `back\slash`,
		Variant:         `say "hi"`,
		ResourceKind:    "HostedCluster",
		Milestone:       "Available",
		BuildID:         "1",
		DurationSeconds: 1,
		TransitionTime:  time.Unix(0, 0),
	}}

	out := Format(samples)
	wantLine := `hypershift_ci_lifecycle_transition_seconds{source_metric="odd\"metric\\name",platform="line1\nline2",job="back\\slash",variant="say \"hi\"",resource_kind="HostedCluster",condition="Available",build_id="1"} 1.000 0`
	if !strings.Contains(out, wantLine) {
		t.Fatalf("Format(samples) missing escaped sample line\ngot:\n%s\nwant line:\n%s", out, wantLine)
	}

	// Three header lines, one sample line, and the EOF line: escaping must not
	// introduce additional physical lines.
	if got := strings.Count(out, "\n"); got != 5 {
		t.Fatalf("Format(samples) has %d lines, want 5:\n%s", got, out)
	}
}

func TestFormatHistograms(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	samples := []store.OpenMetricsSample{
		histSample(hostedMetric, "aws", "ci", "Available", 3, at),
		histSample(hostedMetric, "aws", "ci", "Available", 7, at),
		histSample(hostedMetric, "aws", "ci", "Available", 25, at),
		histSample(hostedMetric, "aws", "ci", "Available", 700, at),
		histSample(hostedMetric, "aws", "ci", "Available", 2000, at),
		histSample(hostedMetric, "gcp", "arm64", "Progressing", 15, at),
		histSample(nodepoolMetric, "aws", "ci", "Available", 4, at),
	}

	out := Format(samples)
	values := sampleValues(t, out)

	// aws/ci/Available: 3, 7, 25, 700, 2000 -> cumulative counts per bucket.
	bounds := []float64{5, 10, 20, 30, 60, 90, 120, 180, 240, 300, 360, 480, 600, 720, 900, 1200, 1500, 1800, 2400}
	cumulative := []uint64{1, 2, 2, 3, 3, 3, 3, 3, 3, 3, 3, 3, 3, 4, 4, 4, 4, 4, 5}
	for i, bound := range bounds {
		key := bucketKey(hostedMetric, "aws", "ci", "Available", strconv.Itoa(int(bound)))
		assertValue(t, values, key, float64(cumulative[i]))
	}
	assertValue(t, values, bucketKey(hostedMetric, "aws", "ci", "Available", "+Inf"), 5)
	assertValue(t, values, seriesKey(hostedMetric+"_sum", "aws", "ci", "Available"), 2735)
	assertValue(t, values, seriesKey(hostedMetric+"_count", "aws", "ci", "Available"), 5)

	// gcp/arm64/Progressing: 15 falls into the (10, 20] bucket.
	assertValue(t, values, bucketKey(hostedMetric, "gcp", "arm64", "Progressing", "5"), 0)
	assertValue(t, values, bucketKey(hostedMetric, "gcp", "arm64", "Progressing", "20"), 1)
	assertValue(t, values, bucketKey(hostedMetric, "gcp", "arm64", "Progressing", "1800"), 1)
	assertValue(t, values, bucketKey(hostedMetric, "gcp", "arm64", "Progressing", "+Inf"), 1)
	assertValue(t, values, seriesKey(hostedMetric+"_sum", "gcp", "arm64", "Progressing"), 15)
	assertValue(t, values, seriesKey(hostedMetric+"_count", "gcp", "arm64", "Progressing"), 1)

	// NodePool samples form their own family and do not leak into the
	// HostedCluster histogram.
	assertValue(t, values, bucketKey(nodepoolMetric, "aws", "ci", "Available", "5"), 1)
	assertValue(t, values, bucketKey(nodepoolMetric, "aws", "ci", "Available", "1800"), 1)
	assertValue(t, values, bucketKey(nodepoolMetric, "aws", "ci", "Available", "+Inf"), 1)
	assertValue(t, values, seriesKey(nodepoolMetric+"_sum", "aws", "ci", "Available"), 4)
	assertValue(t, values, seriesKey(nodepoolMetric+"_count", "aws", "ci", "Available"), 1)

	// Series are ordered deterministically by platform, variant, condition.
	awsIdx := strings.Index(out, bucketKey(hostedMetric, "aws", "ci", "Available", "5"))
	gcpIdx := strings.Index(out, bucketKey(hostedMetric, "gcp", "arm64", "Progressing", "5"))
	if awsIdx < 0 || gcpIdx < 0 || awsIdx > gcpIdx {
		t.Fatalf("hosted cluster histogram series not sorted by labels:\n%s", out)
	}

	hostedIdx := strings.Index(out, "# TYPE "+hostedMetric+" histogram")
	nodepoolIdx := strings.Index(out, "# TYPE "+nodepoolMetric+" histogram")
	if hostedIdx < 0 || nodepoolIdx < 0 || hostedIdx > nodepoolIdx {
		t.Fatalf("histogram families not emitted in deterministic order:\n%s", out)
	}

	if !strings.HasSuffix(out, "# EOF\n") {
		t.Fatalf("output does not end with %q:\n%s", "# EOF\n", out)
	}
}

func TestFormatHistogramLateBuckets(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	// 1400s lands in le="1500"; 2100s lands in le="2400"; 3000s only in +Inf.
	samples := []store.OpenMetricsSample{
		histSample(hostedMetric, "aws", "ci", "Available", 1400, at),
		histSample(hostedMetric, "aws", "ci", "Available", 2100, at),
		histSample(hostedMetric, "aws", "ci", "Available", 3000, at),
	}

	out := Format(samples)
	values := sampleValues(t, out)

	// Cumulative counts: nothing up to le="1200"; 1400 counts at le="1500";
	// 2100 counts at le="2400"; the 3000s sample only at +Inf.
	assertValue(t, values, bucketKey(hostedMetric, "aws", "ci", "Available", "1200"), 0)
	assertValue(t, values, bucketKey(hostedMetric, "aws", "ci", "Available", "1500"), 1)
	assertValue(t, values, bucketKey(hostedMetric, "aws", "ci", "Available", "1800"), 1)
	assertValue(t, values, bucketKey(hostedMetric, "aws", "ci", "Available", "2400"), 2)
	assertValue(t, values, bucketKey(hostedMetric, "aws", "ci", "Available", "+Inf"), 3)
	assertValue(t, values, seriesKey(hostedMetric+"_count", "aws", "ci", "Available"), 3)
	assertValue(t, values, seriesKey(hostedMetric+"_sum", "aws", "ci", "Available"), 6500)
}

func TestFormatIsOrderIndependent(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	samples := []store.OpenMetricsSample{
		histSample(hostedMetric, "aws", "ci", "Available", 3, at),
		histSample(hostedMetric, "aws", "ci", "Available", 7, at),
		histSample(hostedMetric, "gcp", "arm64", "Progressing", 15, at),
		histSample(nodepoolMetric, "azure", "ci", "Available", 45, at),
		{PromMetricName: "custom_source_metric", Platform: "aws", JobName: "job", Variant: "ci", ResourceKind: "HostedCluster", Milestone: "Available", BuildID: "2", DurationSeconds: 12.5, TransitionTime: at},
		{PromMetricName: "custom_source_metric", Platform: "aws", JobName: "job", Variant: "ci", ResourceKind: "HostedCluster", Milestone: "Available", BuildID: "1", DurationSeconds: 9.5, TransitionTime: at},
	}
	reversed := make([]store.OpenMetricsSample, len(samples))
	for i, s := range samples {
		reversed[len(samples)-1-i] = s
	}

	if got, want := Format(reversed), Format(samples); got != want {
		t.Fatalf("Format is not reproducible across input orderings:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteMatchesFormat(t *testing.T) {
	samples := []store.OpenMetricsSample{
		histSample(hostedMetric, "aws", "ci", "Available", 3, time.Unix(1_700_000_000, 0)),
	}

	var b strings.Builder
	if err := Write(&b, samples); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if got, want := b.String(), Format(samples); got != want {
		t.Fatalf("Write() = %q, want Format() = %q", got, want)
	}
}

func TestWritePropagatesError(t *testing.T) {
	wantErr := errors.New("write failed")
	if err := Write(failingWriter{err: wantErr}, nil); !errors.Is(err, wantErr) {
		t.Fatalf("Write() error = %v, want %v", err, wantErr)
	}
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func histSample(metric, platform, variant, condition string, seconds float64, at time.Time) store.OpenMetricsSample {
	return store.OpenMetricsSample{
		PromMetricName:  metric,
		Platform:        platform,
		JobName:         "job",
		Variant:         variant,
		ResourceKind:    "HostedCluster",
		Milestone:       condition,
		BuildID:         "build",
		DurationSeconds: seconds,
		TransitionTime:  at,
	}
}

func seriesKey(metric string, platform, variant, condition string) string {
	return metric + `{platform="` + platform + `",variant="` + variant + `",condition="` + condition + `"}`
}

func bucketKey(metric, platform, variant, condition, le string) string {
	return metric + `_bucket{platform="` + platform + `",variant="` + variant + `",condition="` + condition + `",le="` + le + `"}`
}

// sampleValues parses sample lines into a metric-name-plus-labels key -> value map.
func sampleValues(t *testing.T, out string) map[string]float64 {
	t.Helper()
	values := make(map[string]float64)
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.LastIndexByte(line, ' ')
		if idx < 0 {
			t.Fatalf("malformed sample line %q", line)
		}
		value, err := strconv.ParseFloat(line[idx+1:], 64)
		if err != nil {
			t.Fatalf("parse value in sample line %q: %v", line, err)
		}
		values[line[:idx]] = value
	}
	return values
}

func assertValue(t *testing.T, values map[string]float64, key string, want float64) {
	t.Helper()
	got, ok := values[key]
	if !ok {
		t.Fatalf("missing sample %s", key)
	}
	if got != want {
		t.Fatalf("%s = %v, want %v", key, got, want)
	}
}
