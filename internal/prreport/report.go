// Package prreport compares a pull request's HyperShift lifecycle milestone
// durations against a baseline aggregated from other presubmits and renders the
// result as a GitHub pull request comment.
//
// It is a pure domain package: it performs no I/O and depends only on the
// standard library. Callers are responsible for collecting PR samples and
// baseline statistics.
package prreport

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Status classifies a single milestone comparison against its baseline.
type Status string

const (
	// StatusRegression means the PR is meaningfully slower than the baseline.
	StatusRegression Status = "regression"
	// StatusImprovement means the PR is meaningfully faster than the baseline.
	StatusImprovement Status = "improvement"
	// StatusNeutral means the change is within the noise thresholds.
	StatusNeutral Status = "neutral"
	// StatusNoBaseline means no usable baseline exists for the milestone.
	StatusNoBaseline Status = "no_baseline"
)

// Sample is one lifecycle milestone duration observed in a PR's CI run.
type Sample struct {
	Platform    string  `json:"platform"`
	JobName     string  `json:"job_name"`
	BuildID     string  `json:"build_id"`
	SpyglassURL string  `json:"spyglass_url"`
	Variant     string  `json:"variant"`
	Milestone   string  `json:"milestone"`
	DurationSec float64 `json:"duration_sec"`
}

// Baseline holds historical presubmit statistics for one milestone.
type Baseline struct {
	Platform  string  `json:"platform"`
	Variant   string  `json:"variant"`
	Milestone string  `json:"milestone"`
	Samples   int     `json:"samples"`
	P50Sec    float64 `json:"p50_sec"`
	P95Sec    float64 `json:"p95_sec"`
}

// Comparison is the outcome of comparing one PR sample against its baseline.
type Comparison struct {
	Platform        string   `json:"platform"`
	Variant         string   `json:"variant"`
	Milestone       string   `json:"milestone"`
	BuildID         string   `json:"build_id"`
	SpyglassURL     string   `json:"spyglass_url"`
	PRDurationSec   float64  `json:"pr_duration_sec"`
	BaselineP50Sec  *float64 `json:"baseline_p50_sec"`
	BaselineP95Sec  *float64 `json:"baseline_p95_sec"`
	BaselineSamples int      `json:"baseline_samples"`
	DeltaSec        *float64 `json:"delta_sec"`
	DeltaPct        *float64 `json:"delta_pct"`
	Status          Status   `json:"status"`
}

// Report aggregates the milestone comparisons for a single pull request.
type Report struct {
	PRNumber         int          `json:"pr_number"`
	BaselineDays     int          `json:"baseline_days"`
	Verdict          string       `json:"verdict"`
	RegressionCount  int          `json:"regression_count"`
	ImprovementCount int          `json:"improvement_count"`
	Comparisons      []Comparison `json:"comparisons"`
}

// Verdict values used by Report.Verdict.
const (
	verdictRegression = "regression"
	verdictImproved   = "improved"
	verdictOK         = "ok"
	verdictNoData     = "no_data"
)

// Classification thresholds. A change must clear both a relative and an
// absolute floor before it is reported, which suppresses small, noisy moves.
const (
	regressionPctThreshold  = 20.0  // percent slower than p50
	improvementPctThreshold = -15.0 // percent faster than p50
	minDeltaSec             = 30.0  // seconds of absolute change
	minP95Samples           = 3     // baseline samples needed to trust p95
)

// defaultMilestoneOrder lists the key milestones first so reports lead with
// the milestones operators care about most. Milestones outside this list are
// still compared and appear afterwards in alphabetical order.
var defaultMilestoneOrder = []string{
	"InitialVersionRollout",
	"ControlPlaneVersionCompleted",
	"Available",
	"Ready",
	"KubeAPIServerAvailable",
	"InfrastructureReady",
}

var milestoneRank = func() map[string]int {
	ranks := make(map[string]int, len(defaultMilestoneOrder))
	for i, m := range defaultMilestoneOrder {
		ranks[m] = i
	}
	return ranks
}()

// baselineKey identifies a milestone series for matching and de-duplication.
type baselineKey struct {
	platform  string
	variant   string
	milestone string
}

func keyOf(platform, variant, milestone string) baselineKey {
	return baselineKey{platform: platform, variant: variant, milestone: milestone}
}

// Build compares the given PR samples against the supplied baselines.
//
// Samples are matched to baselines by (platform, variant, milestone). When
// several samples share that key, the last occurrence is kept, so callers may
// pass samples in chronological order and let Build retain the latest run.
//
// A milestone is reported as StatusNoBaseline when no matching baseline
// exists, when the baseline has fewer than one sample, or when its p50 is not
// positive. The returned Report always contains a non-nil Comparisons slice.
func Build(prNumber, baselineDays int, samples []Sample, baselines []Baseline) Report {
	baselineIndex := indexBaselines(baselines)
	latest := collapseAliases(latestSamples(samples))

	comparisons := make([]Comparison, 0, len(latest))
	regressions := 0
	improvements := 0
	for _, sample := range latest {
		baseline, matched := baselineIndex[keyOf(sample.Platform, sample.Variant, sample.Milestone)]
		comparison := compare(sample, baseline, matched)
		switch comparison.Status {
		case StatusRegression:
			regressions++
		case StatusImprovement:
			improvements++
		}
		comparisons = append(comparisons, comparison)
	}

	sort.Slice(comparisons, func(i, j int) bool {
		return lessComparison(comparisons[i], comparisons[j])
	})

	return Report{
		PRNumber:         prNumber,
		BaselineDays:     baselineDays,
		Verdict:          verdict(len(comparisons), regressions, improvements),
		RegressionCount:  regressions,
		ImprovementCount: improvements,
		Comparisons:      comparisons,
	}
}

func indexBaselines(baselines []Baseline) map[baselineKey]Baseline {
	index := make(map[baselineKey]Baseline, len(baselines))
	for _, baseline := range baselines {
		index[keyOf(baseline.Platform, baseline.Variant, baseline.Milestone)] = baseline
	}
	return index
}

// latestSamples de-duplicates samples by milestone key, keeping the last
// occurrence. Insertion order is preserved; Build sorts the final comparisons.
func latestSamples(samples []Sample) []Sample {
	byKey := make(map[baselineKey]Sample, len(samples))
	order := make([]baselineKey, 0, len(samples))
	for _, sample := range samples {
		key := keyOf(sample.Platform, sample.Variant, sample.Milestone)
		if _, seen := byKey[key]; !seen {
			order = append(order, key)
		}
		byKey[key] = sample
	}

	latest := make([]Sample, 0, len(order))
	for _, key := range order {
		latest = append(latest, byKey[key])
	}
	return latest
}

// milestoneAliasGroups lists milestones that measure the same underlying
// lifecycle delay. Each group is ordered by preference: when several aliases
// are present for one (platform, variant), only the highest-priority one is
// kept so a single slow transition is not counted several times. The canonical
// name need not be present; in that case the highest-priority alias that is
// present survives under its own name so baseline matching still works.
var milestoneAliasGroups = [][]string{
	{"Ready", "AllMachinesReady", "AllNodesHealthy"},
	{"InitialVersionRollout", "ClusterVersionAvailable"},
}

// collapseAliases drops samples that duplicate an equivalent milestone for the
// same (platform, variant). Input order is preserved.
func collapseAliases(samples []Sample) []Sample {
	present := make(map[baselineKey]bool, len(samples))
	for _, sample := range samples {
		present[keyOf(sample.Platform, sample.Variant, sample.Milestone)] = true
	}

	collapsed := make([]Sample, 0, len(samples))
	for _, sample := range samples {
		if hasPreferredAlias(present, sample) {
			continue
		}
		collapsed = append(collapsed, sample)
	}
	return collapsed
}

// hasPreferredAlias reports whether sample belongs to an alias group and a
// higher-priority alias of that group is present for the same platform/variant.
func hasPreferredAlias(present map[baselineKey]bool, sample Sample) bool {
	for _, group := range milestoneAliasGroups {
		for rank, name := range group {
			if name != sample.Milestone {
				continue
			}
			for _, preferred := range group[:rank] {
				if present[keyOf(sample.Platform, sample.Variant, preferred)] {
					return true
				}
			}
			return false
		}
	}
	return false
}

func compare(sample Sample, baseline Baseline, matched bool) Comparison {
	comparison := Comparison{
		Platform:      sample.Platform,
		Variant:       sample.Variant,
		Milestone:     sample.Milestone,
		BuildID:       sample.BuildID,
		SpyglassURL:   sample.SpyglassURL,
		PRDurationSec: sample.DurationSec,
	}
	if !matched {
		comparison.Status = StatusNoBaseline
		return comparison
	}

	comparison.BaselineSamples = baseline.Samples
	if baseline.Samples < 1 || baseline.P50Sec <= 0 {
		comparison.Status = StatusNoBaseline
		return comparison
	}

	deltaSec := sample.DurationSec - baseline.P50Sec
	deltaPct := deltaSec / baseline.P50Sec * 100
	comparison.BaselineP50Sec = float64Ptr(baseline.P50Sec)
	if baseline.P95Sec > 0 {
		comparison.BaselineP95Sec = float64Ptr(baseline.P95Sec)
	}
	comparison.DeltaSec = float64Ptr(deltaSec)
	comparison.DeltaPct = float64Ptr(deltaPct)
	comparison.Status = classify(sample.DurationSec, deltaSec, deltaPct, baseline)
	return comparison
}

func classify(prDurationSec, deltaSec, deltaPct float64, baseline Baseline) Status {
	switch {
	case isRegression(prDurationSec, deltaSec, deltaPct, baseline):
		return StatusRegression
	case deltaPct <= improvementPctThreshold && deltaSec <= -minDeltaSec:
		return StatusImprovement
	default:
		return StatusNeutral
	}
}

func isRegression(prDurationSec, deltaSec, deltaPct float64, baseline Baseline) bool {
	return prDurationSec > regressionCeiling(baseline) &&
		deltaPct >= regressionPctThreshold &&
		deltaSec >= minDeltaSec
}

// regressionCeiling returns the duration a PR sample must exceed to be reported
// as a regression. The baseline p95 is used when it is trustworthy (enough
// samples and positive); otherwise the comparison falls back to p50 so the
// relative and absolute thresholds still apply. A change that clears both
// thresholds but stays within p95 is treated as normal baseline noise.
func regressionCeiling(baseline Baseline) float64 {
	if baseline.Samples >= minP95Samples && baseline.P95Sec > 0 {
		return baseline.P95Sec
	}
	return baseline.P50Sec
}

func verdict(comparisons, regressions, improvements int) string {
	switch {
	case comparisons == 0:
		return verdictNoData
	case regressions > 0:
		return verdictRegression
	case improvements > 0:
		return verdictImproved
	default:
		return verdictOK
	}
}

// lessComparison orders comparisons by platform, then variant, then milestone
// priority (key milestones first) with an alphabetical fallback.
func lessComparison(a, b Comparison) bool {
	if a.Platform != b.Platform {
		return a.Platform < b.Platform
	}
	if a.Variant != b.Variant {
		return a.Variant < b.Variant
	}

	aRank, aKnown := milestoneRank[a.Milestone]
	bRank, bKnown := milestoneRank[b.Milestone]
	if aKnown && bKnown && aRank != bRank {
		return aRank < bRank
	}
	if aKnown != bKnown {
		return aKnown
	}
	return a.Milestone < b.Milestone
}

// FormatMarkdown renders a Report as a concise GitHub pull request comment.
func FormatMarkdown(report Report) string {
	var sb strings.Builder

	fmt.Fprintf(&sb, "## PR #%d Performance Report — %s\n\n", report.PRNumber, verdictBadge(report.Verdict))
	fmt.Fprintf(&sb, "Baseline: other presubmits (last **%d** days) p50/p95.\n\n", report.BaselineDays)
	fmt.Fprintf(&sb, "**%d** comparison(s) · **%d** regression(s) · **%d** improvement(s)\n\n",
		len(report.Comparisons), report.RegressionCount, report.ImprovementCount)

	if len(report.Comparisons) == 0 {
		sb.WriteString("_No HostedCluster/NodePool milestone samples were found for this PR._\n")
		return sb.String()
	}

	sb.WriteString("| Platform | Variant | Milestone | PR | Baseline p50 (p95) | Delta | Status | Run |\n")
	sb.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, comparison := range report.Comparisons {
		fmt.Fprintf(&sb, "| %s | %s | %s | %s | %s | %s | %s | %s |\n",
			markdownCell(comparison.Platform),
			markdownCell(comparison.Variant),
			markdownCell(comparison.Milestone),
			fmtDuration(comparison.PRDurationSec),
			baselineCell(comparison),
			deltaCell(comparison),
			statusBadge(comparison.Status),
			runCell(comparison.SpyglassURL),
		)
	}
	return sb.String()
}

func baselineCell(comparison Comparison) string {
	if comparison.BaselineP50Sec == nil {
		return "—"
	}
	cell := fmtDuration(*comparison.BaselineP50Sec)
	if comparison.BaselineP95Sec == nil {
		return cell + " (—)"
	}
	return cell + " (" + fmtDuration(*comparison.BaselineP95Sec) + ")"
}

func deltaCell(comparison Comparison) string {
	if comparison.DeltaSec == nil || comparison.DeltaPct == nil {
		return "—"
	}
	return signedDuration(*comparison.DeltaSec) + " (" + signedPercent(*comparison.DeltaPct) + ")"
}

// fmtDuration renders a duration in seconds as a compact human-readable
// string, for example "45s", "12m 34s", or "1h 2m 3s". Negative durations
// carry a leading minus sign.
func fmtDuration(seconds float64) string {
	sign := ""
	if seconds < 0 {
		sign = "-"
		seconds = -seconds
	}
	total := int64(math.Round(seconds))
	hours := total / 3600
	minutes := (total % 3600) / 60
	secs := total % 60

	switch {
	case hours > 0:
		switch {
		case secs > 0:
			return fmt.Sprintf("%s%dh %dm %ds", sign, hours, minutes, secs)
		case minutes > 0:
			return fmt.Sprintf("%s%dh %dm", sign, hours, minutes)
		default:
			return fmt.Sprintf("%s%dh", sign, hours)
		}
	case minutes > 0:
		if secs > 0 {
			return fmt.Sprintf("%s%dm %ds", sign, minutes, secs)
		}
		return fmt.Sprintf("%s%dm", sign, minutes)
	default:
		return fmt.Sprintf("%s%ds", sign, secs)
	}
}

func signedDuration(seconds float64) string {
	if seconds > 0 {
		return "+" + fmtDuration(seconds)
	}
	return fmtDuration(seconds)
}

func signedPercent(percent float64) string {
	if percent > 0 {
		return fmt.Sprintf("+%.1f%%", percent)
	}
	return fmt.Sprintf("%.1f%%", percent)
}

func verdictBadge(verdict string) string {
	switch verdict {
	case verdictRegression:
		return "🔴 Regression"
	case verdictImproved:
		return "🟢 Improved"
	case verdictOK:
		return "✅ OK"
	case verdictNoData:
		return "⚪ No data"
	default:
		return verdict
	}
}

func statusBadge(status Status) string {
	switch status {
	case StatusRegression:
		return "🔴 regression"
	case StatusImprovement:
		return "🟢 improvement"
	case StatusNoBaseline:
		return "⚫ no baseline"
	default:
		return "⚪ neutral"
	}
}

func runCell(spyglassURL string) string {
	if spyglassURL == "" {
		return "—"
	}
	return "[run](" + spyglassURL + ")"
}

func markdownCell(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "—"
	}
	return strings.ReplaceAll(value, "|", "\\|")
}

func float64Ptr(value float64) *float64 {
	return &value
}
