package store

import (
	"context"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/parser"
	"github.com/hypershift-community/lifecycle-perf/internal/promdump"
	"github.com/hypershift-community/lifecycle-perf/internal/prreport"
)

// RunRecord represents one scraped Prow job execution.
type RunRecord struct {
	BuildID         string    `json:"build_id"`
	JobName         string    `json:"job_name"`
	JobType         string    `json:"job_type"`
	Platform        string    `json:"platform"`
	Branch          string    `json:"branch"`
	PRNumber        *int      `json:"pr_number,omitempty"`
	PRAuthor        string    `json:"pr_author,omitempty"`
	PRTitle         string    `json:"pr_title,omitempty"`
	BaseSHA         string    `json:"base_sha,omitempty"`
	HeadSHA         string    `json:"head_sha,omitempty"`
	Result          string    `json:"result"`
	StartedAt       time.Time `json:"started_at"`
	DurationSeconds float64   `json:"duration_seconds"`
	SpyglassURL     string    `json:"spyglass_url"`
	GCSPrefix       string    `json:"gcs_prefix"`
	ClusterCount    int       `json:"cluster_count"`
	ScrapedAt       time.Time `json:"scraped_at"`
}

// TrendFilter filters dashboard queries.
type TrendFilter struct {
	Platform       string
	JobType        string
	Branch         string
	JobName        string
	Variant        string
	ReleaseVersion string
	Milestone      string
	Days           int
	ExcludeFlapped bool
	OnlySuccess    bool
}

// RunFilter filters the recent-runs listing.
type RunFilter struct {
	Platform       string
	JobType        string
	Branch         string
	JobName        string
	Variant        string
	ReleaseVersion string
	Days           int
	OnlySuccess    bool
	ExcludeFlapped bool
	Limit          int
	Offset         int
}

// Bound on the recent-runs page size. DefaultRunLimit keeps the dashboard's
// first paint cheap; MaxRunLimit caps a single request so a large limit cannot
// pull the whole table into memory.
const (
	DefaultRunLimit = 50
	MaxRunLimit     = 500
)

// NormalizeRunPagination clamps a requested limit/offset pair to the bounds
// ListRuns applies, so callers can report the same page the store returns.
// A non-positive limit uses DefaultRunLimit; a negative offset means the first
// page.
func NormalizeRunPagination(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = DefaultRunLimit
	}
	if limit > MaxRunLimit {
		limit = MaxRunLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// SummaryStats provides high-level KPI metrics for the dashboard header.
type SummaryStats struct {
	TotalRuns                int                   `json:"total_runs"`
	TotalClusters            int                   `json:"total_clusters"`
	TotalMilestones          int                   `json:"total_milestones"`
	LastScrapedAt            *time.Time            `json:"last_scraped_at,omitempty"`
	OldestRunAt              *time.Time            `json:"oldest_run_at,omitempty"`
	NewestRunAt              *time.Time            `json:"newest_run_at,omitempty"`
	PlatformSummary          []PlatformSummaryItem `json:"platform_summary"`
	AvailableJobs            []string              `json:"available_jobs"`
	AvailableReleaseVersions []string              `json:"available_release_versions"`
	AvailableVariant         []VariantOption       `json:"available_variants"`
	AvailableMiles           []MilestoneOption     `json:"available_milestones"`
}

type PlatformSummaryItem struct {
	Platform             string   `json:"platform"`
	RunCount             int      `json:"run_count"`
	ClusterCount         int      `json:"cluster_count"`
	P50ControlPlaneSec   *float64 `json:"p50_control_plane_sec"`
	P95ControlPlaneSec   *float64 `json:"p95_control_plane_sec"`
	P50InitialVersionSec *float64 `json:"p50_initial_version_sec"`
	P95InitialVersionSec *float64 `json:"p95_initial_version_sec"`
	P50NodePoolReadySec  *float64 `json:"p50_nodepool_ready_sec"`
	P95NodePoolReadySec  *float64 `json:"p95_nodepool_ready_sec"`

	SelectedMilestone string   `json:"selected_milestone,omitempty"`
	SelectedSamples   int      `json:"selected_samples"`
	P50SelectedSec    *float64 `json:"p50_selected_sec"`
	P95SelectedSec    *float64 `json:"p95_selected_sec"`
}

type VariantOption struct {
	Platform string `json:"platform"`
	Variant  string `json:"variant"`
	Count    int    `json:"count"`
}

type MilestoneOption struct {
	ResourceKind   string `json:"resource_kind"`
	Milestone      string `json:"milestone"`
	PromMetricName string `json:"prom_metric_name"`
	Count          int    `json:"count"`
}

// TrendPoint represents one data point in the time-series chart.
type TrendPoint struct {
	BuildID         string    `json:"build_id"`
	StartedAt       time.Time `json:"started_at"`
	Platform        string    `json:"platform"`
	JobName         string    `json:"job_name"`
	Variant         string    `json:"variant"`
	ClusterName     string    `json:"cluster_name"`
	Milestone       string    `json:"milestone"`
	ResourceKind    string    `json:"resource_kind"`
	DurationSeconds float64   `json:"duration_seconds"`
	FlappedLikely   bool      `json:"flapped_likely"`
	PRNumber        *int      `json:"pr_number,omitempty"`
	Result          string    `json:"result"`
	SpyglassURL     string    `json:"spyglass_url"`
}

// DailyBucket holds aggregated daily p25/p50/p75/p95/mean stats for a
// milestone. Samples is the day's sample count (the chart's "n"), and BaseSHAs
// lists distinct base commit SHAs seen that day in first-appearance order so
// the UI can draw commit-change markers.
type DailyBucket struct {
	Day      string   `json:"day"`
	Platform string   `json:"platform"`
	Samples  int      `json:"samples"`
	P25Sec   float64  `json:"p25_sec"`
	P50Sec   float64  `json:"p50_sec"`
	P75Sec   float64  `json:"p75_sec"`
	P95Sec   float64  `json:"p95_sec"`
	MeanSec  float64  `json:"mean_sec"`
	MinSec   float64  `json:"min_sec"`
	MaxSec   float64  `json:"max_sec"`
	BaseSHAs []string `json:"base_shas,omitempty"`
}

// BaseSHAChange records the first time a new base commit was observed, letting
// the trend chart place a vertical marker where the tested commit changed.
type BaseSHAChange struct {
	BaseSHA   string    `json:"base_sha"`
	BuildID   string    `json:"build_id"`
	StartedAt time.Time `json:"started_at"`
}

// TrendsResult is the full trend payload: the capped point series plus the
// uncapped totals needed to tell the UI its series was truncated.
type TrendsResult struct {
	Points         []TrendPoint    `json:"points"`
	Daily          []DailyBucket   `json:"daily"`
	Total          int             `json:"total"`
	Truncated      bool            `json:"truncated"`
	BaseSHAChanges []BaseSHAChange `json:"base_sha_changes"`
}

// MilestoneBreakdown summarizes p50/p95 across all milestones for a platform/variant waterfall chart.
type MilestoneBreakdown struct {
	ResourceKind   string  `json:"resource_kind"`
	Milestone      string  `json:"milestone"`
	PromMetricName string  `json:"prom_metric_name"`
	Platform       string  `json:"platform"`
	Samples        int     `json:"samples"`
	P50Sec         float64 `json:"p50_sec"`
	P95Sec         float64 `json:"p95_sec"`
	MeanSec        float64 `json:"mean_sec"`
}

// RunDetail contains one Prow run plus all parsed clusters and milestones.
type RunDetail struct {
	Run      RunRecord              `json:"run"`
	Clusters []parser.ClusterTiming `json:"clusters"`
}

// PodBreakdownItem summarizes control-plane pod startup timings for one
// platform/component pair.
type PodBreakdownItem struct {
	Platform            string   `json:"platform"`
	Component           string   `json:"component"`
	Samples             int      `json:"samples"`
	P50ReadySec         *float64 `json:"p50_ready_sec"`
	P95ReadySec         *float64 `json:"p95_ready_sec"`
	MeanReadySec        *float64 `json:"mean_ready_sec"`
	P50SinceCreationSec *float64 `json:"p50_since_creation_sec"`
	P95SinceCreationSec *float64 `json:"p95_since_creation_sec"`
	AvgRestarts         float64  `json:"avg_restarts"`
	RestartRatePct      float64  `json:"restart_rate_pct"`
	TopRestartReason    string   `json:"top_restart_reason,omitempty"`
}

// TeardownStatsItem summarizes teardown durations for one platform/variant pair.
type TeardownStatsItem struct {
	Platform           string   `json:"platform"`
	Variant            string   `json:"variant"`
	Samples            int      `json:"samples"`
	SucceededCount     int      `json:"succeeded_count"`
	P50HCDestroySec    *float64 `json:"p50_hc_destroy_sec"`
	P95HCDestroySec    *float64 `json:"p95_hc_destroy_sec"`
	P50InfraDestroySec *float64 `json:"p50_infra_destroy_sec"`
	P95InfraDestroySec *float64 `json:"p95_infra_destroy_sec"`
	P50TotalDestroySec *float64 `json:"p50_total_destroy_sec"`
	P95TotalDestroySec *float64 `json:"p95_total_destroy_sec"`
}

// TeardownPoint is one cluster's teardown observation for the time-series view.
type TeardownPoint struct {
	BuildID         string    `json:"build_id"`
	StartedAt       time.Time `json:"started_at"`
	Platform        string    `json:"platform"`
	Variant         string    `json:"variant"`
	ClusterName     string    `json:"cluster_name"`
	HCDestroySec    *float64  `json:"hc_destroy_sec"`
	InfraDestroySec *float64  `json:"infra_destroy_sec"`
	TotalDestroySec *float64  `json:"total_destroy_sec"`
	Succeeded       bool      `json:"succeeded"`
	PRNumber        *int      `json:"pr_number,omitempty"`
	SpyglassURL     string    `json:"spyglass_url"`
}

// OpenMetricsSample is used to synthesize Prometheus/OpenMetrics output from stored milestones.
type OpenMetricsSample struct {
	PromMetricName  string
	Platform        string
	JobName         string
	Variant         string
	ResourceKind    string
	Milestone       string
	BuildID         string
	ClusterName     string
	DurationSeconds float64
	TransitionTime  time.Time
}

// Store abstracts persistence so PostgreSQL can later be swapped or mirrored to BigQuery/TSDB.
type Store interface {
	Migrate(ctx context.Context) error
	HasBuild(ctx context.Context, buildID string) (bool, error)
	SaveRun(ctx context.Context, run RunRecord, clusters []parser.ClusterTiming) error
	SavePromObservations(ctx context.Context, buildID string, obs []promdump.Observation) error
	GetSummary(ctx context.Context, filter TrendFilter) (*SummaryStats, error)
	GetTrends(ctx context.Context, filter TrendFilter) ([]TrendPoint, []DailyBucket, error)
	GetBreakdown(ctx context.Context, filter TrendFilter) ([]MilestoneBreakdown, error)
	ListRuns(ctx context.Context, filter RunFilter) ([]RunRecord, int, error)
	GetRunDetail(ctx context.Context, buildID string) (*RunDetail, error)
	ListOpenMetricsSamples(ctx context.Context, days int, excludeFlapped, onlySuccess bool) ([]OpenMetricsSample, error)
	SavePodTimings(ctx context.Context, buildID, platform, variant, clusterName string, pods []parser.PodTiming) error
	GetPodBreakdown(ctx context.Context, filter TrendFilter) ([]PodBreakdownItem, error)
	SaveTeardownTimings(ctx context.Context, buildID string, teardowns []parser.TeardownTiming) error
	GetTeardownStats(ctx context.Context, filter TrendFilter) ([]TeardownStatsItem, []TeardownPoint, error)
	GetPRSamples(ctx context.Context, prNumber int, onlySuccess, excludeFlapped bool) ([]prreport.Sample, error)
	GetBaselineStats(ctx context.Context, days int, excludePR int, onlySuccess, excludeFlapped bool) ([]prreport.Baseline, error)
	Close()
}

// ScrapeLocker serializes scraper runs across processes so that a scheduled
// CronJob and a manual backfill Job cannot scrape the same GCS artifacts at
// the same time. Callers must invoke release once the scrape completes; the
// release function is idempotent and safe to call on an already-canceled
// context.
type ScrapeLocker interface {
	// TryAcquireScrapeLock attempts to take the cross-process scrape lock
	// without blocking. When acquired is false the lock is held by another
	// scraper and release is nil; callers should exit cleanly.
	TryAcquireScrapeLock(ctx context.Context) (release func(context.Context) error, acquired bool, err error)
}

// ScrapeHeartbeatRecorder records that the scraper completed a clean discovery
// pass, independent of whether it found any new builds. Freshness queries read
// this timestamp so a quiet period (no new builds) is not mistaken for a
// stale-data outage.
type ScrapeHeartbeatRecorder interface {
	RecordScrapeHeartbeat(ctx context.Context, at time.Time, discovered, scraped, failed int) error
}

// HealthStatus reports liveness of the data pipeline itself: whether the
// database answers, how long since the scraper last wrote a run, and how stale
// the newest scraped run is.
type HealthStatus struct {
	Healthy            bool       `json:"healthy"`
	LastScrapedAt      *time.Time `json:"last_scraped_at,omitempty"`
	NewestRunStartedAt *time.Time `json:"newest_run_started_at,omitempty"`
	ScrapeLagSeconds   *float64   `json:"scrape_lag_seconds,omitempty"`
	DataAgeSeconds     *float64   `json:"data_age_seconds,omitempty"`
	TotalRuns          int        `json:"total_runs"`
}

// PassRateItem counts run outcomes for one platform (or the overall total).
// NoClusters isolates non-success runs that never provisioned a cluster
// (cluster_count = 0 or duration < 60s), which are usually job aborts rather
// than product regressions.
type PassRateItem struct {
	Platform               string  `json:"platform,omitempty"`
	Total                  int     `json:"total"`
	Success                int     `json:"success"`
	Failure                int     `json:"failure"`
	Aborted                int     `json:"aborted"`
	NoClusters             int     `json:"no_clusters"`
	PassRatePct            float64 `json:"pass_rate_pct"`
	PassRateExclAbortedPct float64 `json:"pass_rate_excl_aborted_pct"`
}

// PassRateDayItem is one day of pass-rate counts for one platform.
type PassRateDayItem struct {
	Day      string `json:"day"`
	Platform string `json:"platform"`
	PassRateItem
}

// PassRateStats always evaluates every run result (it ignores OnlySuccess) so
// dashboards can plot true pass rates alongside latency trends.
type PassRateStats struct {
	PassRateItem
	Platforms []PassRateItem    `json:"platforms"`
	Daily     []PassRateDayItem `json:"daily"`
}

// SlowModeSummary is the per-platform slow-mode roll-up for one milestone.
type SlowModeSummary struct {
	Platform  string  `json:"platform"`
	Total     int     `json:"total"`
	SlowCount int     `json:"slow_count"`
	SlowPct   float64 `json:"slow_pct"`
	P50Sec    float64 `json:"p50_sec"`
	P95Sec    float64 `json:"p95_sec"`
}

// SlowModeBucket is one fixed-width histogram bucket of milestone durations.
type SlowModeBucket struct {
	Platform       string  `json:"platform"`
	BucketStartSec float64 `json:"bucket_start_sec"`
	BucketEndSec   float64 `json:"bucket_end_sec"`
	Count          int     `json:"count"`
}

// SlowModeRun ranks one run by how many of its clusters were slow.
type SlowModeRun struct {
	BuildID        string    `json:"build_id"`
	StartedAt      time.Time `json:"started_at"`
	Platform       string    `json:"platform"`
	PRNumber       *int      `json:"pr_number,omitempty"`
	BaseSHA        string    `json:"base_sha,omitempty"`
	ReleaseVersion string    `json:"release_version,omitempty"`
	TotalClusters  int       `json:"total_clusters"`
	SlowClusters   int       `json:"slow_clusters"`
	SlowPct        float64   `json:"slow_pct"`
	MaxSec         float64   `json:"max_sec"`
	SpyglassURL    string    `json:"spyglass_url"`
}

// SlowModeStats is the full slow-mode payload: per-platform summary,
// histogram buckets and the worst offending runs (capped at 20).
type SlowModeStats struct {
	Milestone    string            `json:"milestone"`
	ThresholdSec float64           `json:"threshold_sec"`
	Platforms    []SlowModeSummary `json:"platforms"`
	Histogram    []SlowModeBucket  `json:"histogram"`
	WorstRuns    []SlowModeRun     `json:"worst_runs"`
}

// PhaseWaterfallItem summarizes one lifecycle phase across clusters. Phases
// are derived per cluster from consecutive milestone transitions and then
// aggregated, so the percentiles are true distributions rather than
// differences of percentiles.
type PhaseWaterfallItem struct {
	Platform   string  `json:"platform,omitempty"`
	PhaseOrder int     `json:"phase_order"`
	PhaseName  string  `json:"phase_name"`
	Plane      string  `json:"plane"`
	Samples    int     `json:"samples"`
	P50Sec     float64 `json:"p50_sec"`
	P95Sec     float64 `json:"p95_sec"`
	MeanSec    float64 `json:"mean_sec"`
}

// VariantStatItem is per-platform/variant distribution for one milestone,
// computed server-side so it is never clipped by the trend point cap.
type VariantStatItem struct {
	Platform string  `json:"platform"`
	Variant  string  `json:"variant"`
	Samples  int     `json:"samples"`
	P50Sec   float64 `json:"p50_sec"`
	P95Sec   float64 `json:"p95_sec"`
	MinSec   float64 `json:"min_sec"`
	MaxSec   float64 `json:"max_sec"`
}

// PoolMetrics is a portable snapshot of pgxpool.Stat, safe to export as
// Prometheus gauges without leaking pgx types to callers.
type PoolMetrics struct {
	AcquiredConns           int32 `json:"acquired_conns"`
	IdleConns               int32 `json:"idle_conns"`
	TotalConns              int32 `json:"total_conns"`
	MaxConns                int32 `json:"max_conns"`
	AcquireCount            int64 `json:"acquire_count"`
	EmptyAcquireCount       int64 `json:"empty_acquire_count"`
	CanceledAcquireCount    int64 `json:"canceled_acquire_count"`
	NewConnsCount           int64 `json:"new_conns_count"`
	MaxIdleDestroyCount     int64 `json:"max_idle_destroy_count"`
	MaxLifetimeDestroyCount int64 `json:"max_lifetime_destroy_count"`
}

// SREStore is the narrow observability surface added for SRE dashboards. It is
// deliberately separate from Store so existing fakes keep compiling.
type SREStore interface {
	GetHealthStatus(ctx context.Context) (*HealthStatus, error)
	GetPassRateStats(ctx context.Context, filter TrendFilter) (*PassRateStats, error)
	GetSlowModeStats(ctx context.Context, filter TrendFilter, thresholdSec float64) (*SlowModeStats, error)
	GetPhaseWaterfall(ctx context.Context, filter TrendFilter) ([]PhaseWaterfallItem, error)
	GetVariantStats(ctx context.Context, filter TrendFilter) ([]VariantStatItem, error)
	GetTrendsWithMeta(ctx context.Context, filter TrendFilter) (*TrendsResult, error)
	PoolStats() PoolMetrics
}

// PromGaugeStat summarizes the transient per-cluster gauges in
// prom_observations for one (platform, metric, condition, resource kind).
type PromGaugeStat struct {
	Platform     string   `json:"platform"`
	MetricName   string   `json:"metric_name"`
	Condition    string   `json:"condition"`
	ResourceKind string   `json:"resource_kind"`
	Samples      int      `json:"samples"`
	Builds       int      `json:"builds"`
	P50Sec       *float64 `json:"p50_sec"`
	P95Sec       *float64 `json:"p95_sec"`
	MinSec       *float64 `json:"min_sec"`
	MaxSec       *float64 `json:"max_sec"`
}

// PromHistogramStat summarizes the transition histograms in prom_histograms for
// one (platform, metric, resource kind, condition) after merging every build's
// snapshot in the window.
type PromHistogramStat struct {
	Platform      string   `json:"platform"`
	MetricName    string   `json:"metric_name"`
	ResourceKind  string   `json:"resource_kind"`
	Condition     string   `json:"condition"`
	Builds        int      `json:"builds"`
	SampleCount   uint64   `json:"sample_count"`
	MeanSec       *float64 `json:"mean_sec"`
	P50Sec        *float64 `json:"p50_sec"`
	P95Sec        *float64 `json:"p95_sec"`
	MaxBucketLE   float64  `json:"max_bucket_le"`
	OverflowCount uint64   `json:"overflow_count"`
}

// PromMetricsSummary is the aggregated payload behind /api/v1/prommetrics,
// combining the transient gauges and the transition histograms.
type PromMetricsSummary struct {
	BuildsWithDump int                 `json:"builds_with_dump"`
	Gauges         []PromGaugeStat     `json:"gauges"`
	Histograms     []PromHistogramStat `json:"histograms"`
}

// PromHistogramWriter persists parsed transition histograms. It is deliberately
// separate from Store so existing fakes keep compiling.
type PromHistogramWriter interface {
	SavePromHistograms(ctx context.Context, buildID string, hists []promdump.Histogram) error
}

// PromMetricsReader reads the aggregated prom metrics summary.
type PromMetricsReader interface {
	GetPromMetricsSummary(ctx context.Context, filter TrendFilter) (*PromMetricsSummary, error)
}
