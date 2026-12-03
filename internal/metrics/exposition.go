package metrics

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

var labelValueEscaper = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	"\n", `\n`,
)

type labelPair struct {
	name  string
	value string
}

func (m *Metrics) render(snapshot Snapshot, httpData httpSnapshot) string {
	var b strings.Builder
	writeHealth(&b, snapshot)
	writePool(&b, snapshot.Pool)
	writeOutcomes(&b, snapshot.Platforms)
	writeSlowModes(&b, snapshot.SlowModes)
	writeMilestones(&b, snapshot.Milestones)
	writeHTTP(&b, httpData)
	return b.String()
}

func writeHealth(b *strings.Builder, snapshot Snapshot) {
	writeFamilyHeader(b, "hcp_perf_db_up", "gauge", "Whether the lifecycle database is reachable.")
	writeSample(b, "hcp_perf_db_up", nil, boolValue(snapshot.DBUp))

	writeFamilyHeader(b, "hcp_perf_scrape_last_success_timestamp_seconds", "gauge", "Unix timestamp of the most recent successful scrape.")
	writeSample(b, "hcp_perf_scrape_last_success_timestamp_seconds", nil, timestampValue(snapshot.LastScrapedAt))

	writeFamilyHeader(b, "hcp_perf_scrape_lag_seconds", "gauge", "Seconds between the newest stored scrape and now.")
	writeSample(b, "hcp_perf_scrape_lag_seconds", nil, formatFloat(snapshot.ScrapeLagSec))

	writeFamilyHeader(b, "hcp_perf_newest_run_timestamp_seconds", "gauge", "Unix timestamp of the newest Prow run start time.")
	writeSample(b, "hcp_perf_newest_run_timestamp_seconds", nil, timestampValue(snapshot.NewestRunAt))
}

func writePool(b *strings.Builder, pool PoolStats) {
	writeFamilyHeader(b, "hcp_perf_db_pool_connections", "gauge", "PostgreSQL pool connections by state.")
	states := []struct {
		name  string
		value int32
	}{
		{"acquired", pool.AcquiredConns},
		{"idle", pool.IdleConns},
		{"total", pool.TotalConns},
		{"max", pool.MaxConns},
	}
	for _, state := range states {
		writeSample(b, "hcp_perf_db_pool_connections", []labelPair{{"state", state.name}}, strconv.FormatInt(int64(state.value), 10))
	}
}

func writeOutcomes(b *strings.Builder, platforms []PlatformOutcomes) {
	platforms = slices.Clone(platforms)
	slices.SortFunc(platforms, func(a, c PlatformOutcomes) int {
		return strings.Compare(a.Platform, c.Platform)
	})

	writeFamilyHeader(b, "hcp_perf_runs_pass_rate_ratio", "gauge", "Share of runs with a SUCCESS outcome by platform.")
	for _, platform := range platforms {
		writeSample(b, "hcp_perf_runs_pass_rate_ratio", []labelPair{{"platform", platform.Platform}}, formatFloat(platform.PassRateRatio))
	}

	writeFamilyHeader(b, "hcp_perf_runs_total", "counter", "Stored Prow runs by platform and outcome.")
	for _, platform := range platforms {
		outcomes := []struct {
			name  string
			value int64
		}{
			{"SUCCESS", platform.Success},
			{"FAILURE", platform.Failure},
			{"ABORTED", platform.Aborted},
			{"NO_CLUSTERS", platform.NoClusters},
		}
		for _, outcome := range outcomes {
			writeSample(b, "hcp_perf_runs_total", []labelPair{
				{"platform", platform.Platform},
				{"outcome", outcome.name},
			}, strconv.FormatInt(outcome.value, 10))
		}
	}
}

func writeSlowModes(b *strings.Builder, slowModes []SlowModeRatio) {
	slowModes = slices.Clone(slowModes)
	slices.SortFunc(slowModes, func(a, c SlowModeRatio) int {
		return strings.Compare(a.Platform, c.Platform)
	})

	writeFamilyHeader(b, "hcp_perf_slow_mode_ratio", "gauge", "Share of InitialVersionRollout samples slower than 25 minutes by platform.")
	for _, slowMode := range slowModes {
		writeSample(b, "hcp_perf_slow_mode_ratio", []labelPair{{"platform", slowMode.Platform}}, formatFloat(slowMode.SlowRatio))
	}
}

func writeMilestones(b *strings.Builder, milestones []MilestoneQuantiles) {
	milestones = slices.Clone(milestones)
	slices.SortFunc(milestones, func(a, c MilestoneQuantiles) int {
		return cmp.Or(
			strings.Compare(a.Platform, c.Platform),
			strings.Compare(a.Variant, c.Variant),
			strings.Compare(a.Milestone, c.Milestone),
		)
	})

	writeFamilyHeader(b, "hcp_perf_milestone_duration_seconds", "gauge", "Pre-computed lifecycle milestone duration quantiles.")
	for _, milestone := range milestones {
		labels := []labelPair{
			{"platform", milestone.Platform},
			{"variant", milestone.Variant},
			{"milestone", milestone.Milestone},
		}
		writeSample(b, "hcp_perf_milestone_duration_seconds", append(labels, labelPair{"quantile", "0.5"}), formatFloat(milestone.P50Sec))
		writeSample(b, "hcp_perf_milestone_duration_seconds", append(labels, labelPair{"quantile", "0.95"}), formatFloat(milestone.P95Sec))
	}

	writeFamilyHeader(b, "hcp_perf_milestone_samples_total", "gauge", "Number of samples behind the milestone quantiles.")
	for _, milestone := range milestones {
		writeSample(b, "hcp_perf_milestone_samples_total", []labelPair{
			{"platform", milestone.Platform},
			{"variant", milestone.Variant},
			{"milestone", milestone.Milestone},
		}, strconv.FormatInt(milestone.Samples, 10))
	}
}

func writeHTTP(b *strings.Builder, httpData httpSnapshot) {
	requestKeys := make([]requestKey, 0, len(httpData.requests))
	for key := range httpData.requests {
		requestKeys = append(requestKeys, key)
	}
	slices.SortFunc(requestKeys, compareRequestKeys)

	writeFamilyHeader(b, "hcp_perf_http_requests_total", "counter", "HTTP requests processed by method, normalized route, and status.")
	for _, key := range requestKeys {
		writeSample(b, "hcp_perf_http_requests_total", requestLabels(key), strconv.FormatUint(httpData.requests[key], 10))
	}

	histogramKeys := make([]requestKey, 0, len(httpData.histograms))
	for key := range httpData.histograms {
		histogramKeys = append(histogramKeys, key)
	}
	slices.SortFunc(histogramKeys, compareRequestKeys)

	writeFamilyHeader(b, "hcp_perf_http_request_duration_seconds", "histogram", "HTTP request duration in seconds by method, normalized route, and status.")
	for _, key := range histogramKeys {
		histogram := httpData.histograms[key]
		labels := requestLabels(key)
		for i, upperBound := range durationBuckets {
			bucketLabels := append(labels, labelPair{"le", formatFloat(upperBound)})
			writeSample(b, "hcp_perf_http_request_duration_seconds_bucket", bucketLabels, strconv.FormatUint(histogram.buckets[i], 10))
		}
		writeSample(b, "hcp_perf_http_request_duration_seconds_bucket", append(labels, labelPair{"le", "+Inf"}), strconv.FormatUint(histogram.count, 10))
		writeSample(b, "hcp_perf_http_request_duration_seconds_sum", labels, formatFloat(float64(histogram.sumNanos)/float64(time.Second)))
		writeSample(b, "hcp_perf_http_request_duration_seconds_count", labels, strconv.FormatUint(histogram.count, 10))
	}
}

func compareRequestKeys(a, c requestKey) int {
	return cmp.Or(
		strings.Compare(a.method, c.method),
		strings.Compare(a.route, c.route),
		cmp.Compare(a.status, c.status),
	)
}

func requestLabels(key requestKey) []labelPair {
	return []labelPair{
		{"method", key.method},
		{"route", key.route},
		{"status", statusLabel(key.status)},
	}
}

func writeFamilyHeader(b *strings.Builder, name, metricType, help string) {
	b.WriteString("# HELP ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(help)
	b.WriteByte('\n')
	b.WriteString("# TYPE ")
	b.WriteString(name)
	b.WriteByte(' ')
	b.WriteString(metricType)
	b.WriteByte('\n')
}

func writeSample(b *strings.Builder, name string, labels []labelPair, value string) {
	b.WriteString(name)
	if len(labels) > 0 {
		b.WriteByte('{')
		for i, label := range labels {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(label.name)
			b.WriteString(`="`)
			b.WriteString(labelValueEscaper.Replace(label.value))
			b.WriteByte('"')
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(value)
	b.WriteByte('\n')
}

func boolValue(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

func timestampValue(value time.Time) string {
	if value.IsZero() {
		return "0"
	}
	return strconv.FormatInt(value.Unix(), 10)
}

func formatFloat(value float64) string {
	switch {
	case math.IsNaN(value):
		return "NaN"
	case math.IsInf(value, 1):
		return "+Inf"
	case math.IsInf(value, -1):
		return "-Inf"
	default:
		return strconv.FormatFloat(value, 'g', -1, 64)
	}
}
