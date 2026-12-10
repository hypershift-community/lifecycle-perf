package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/parser"
)

// TestLivePostgresQueries exercises every dashboard query against a real
// PostgreSQL so SQL errors (bad GROUP BY, invalid aggregate, view drift) are
// caught in CI where no unit test can see them. It is skipped unless
// HCPPERF_TEST_DATABASE_URL points at a disposable database.
func TestLivePostgresQueries(t *testing.T) {
	dsn := os.Getenv("HCPPERF_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HCPPERF_TEST_DATABASE_URL not set; skipping live PostgreSQL check")
	}
	ctx := context.Background()
	st, err := NewPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	const platform = "zz-livetest"
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	buildID := "livetest-" + time.Now().UTC().Format("20060102T150405.000000000")

	run := RunRecord{
		BuildID: buildID, JobName: "periodic-livetest", JobType: "periodic",
		Platform: platform, Branch: "main", BaseSHA: "sha-live-1",
		Result: "SUCCESS", StartedAt: base, DurationSeconds: 3600,
		SpyglassURL: "https://example.test/spyglass", GCSPrefix: "gs://bucket/" + buildID,
	}
	sec := func(v float64) *float64 { return &v }
	cluster := parser.ClusterTiming{
		Variant:                "default",
		ClusterName:            "c1",
		Platform:               platform,
		ReleaseVersion:         "4.19.0",
		CreationTime:           base,
		ControlPlaneReadySec:   sec(900),
		InitialVersionReadySec: sec(1600),
		NodePoolReadySec:       sec(1200),
	}
	add := func(kind, name, milestone string, offset float64, flapped bool) {
		dur := offset
		cluster.Milestones = append(cluster.Milestones, parser.ConditionMilestone{
			ResourceKind: kind, ResourceName: name, Milestone: milestone,
			PromMetricName: "hypershift_test_seconds", Status: "True",
			TransitionTime:  base.Add(time.Duration(offset * float64(time.Second))),
			DurationSeconds: dur, FlappedLikely: flapped,
		})
	}
	add("HostedCluster", "c1", "InfrastructureReady", 100, false)
	add("HostedCluster", "c1", "EtcdAvailable", 300, false)
	add("HostedCluster", "c1", "KubeAPIServerAvailable", 600, false)
	add("HostedCluster", "c1", "ControlPlaneVersionCompleted", 900, false)
	add("HostedCluster", "c1", "Available", 950, true)
	add("NodePool", "c1-np", "Ready", 1200, false)
	add("HostedCluster", "c1", "InitialVersionRollout", 1600, false)
	add("HostedCluster", "c1", "ClusterVersionAvailable", 1700, false)

	defer func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM prow_runs WHERE build_id = $1`, buildID)
	}()
	if err := st.SaveRun(ctx, run, []parser.ClusterTiming{cluster}); err != nil {
		t.Fatalf("save run: %v", err)
	}
	if err := st.SavePodTimings(ctx, buildID, platform, "default", "c1", []parser.PodTiming{
		{Component: "kube-apiserver", PodName: "kas-0", CreationTime: base, ReadySec: sec(30), SinceClusterCreationSec: sec(700), RestartCount: 2},
		{Component: "etcd", PodName: "etcd-0", CreationTime: base, ReadySec: sec(20), SinceClusterCreationSec: sec(400)},
	}); err != nil {
		t.Fatalf("save pods: %v", err)
	}
	if err := st.SaveTeardownTimings(ctx, buildID, []parser.TeardownTiming{
		{Platform: platform, Variant: "default", ClusterName: "c1", StartedAt: base.Add(time.Hour), HCDestroySec: sec(120), InfraDestroySec: sec(300), TotalDestroySec: sec(420), Succeeded: true},
	}); err != nil {
		t.Fatalf("save teardowns: %v", err)
	}
	// A run that dies before provisioning a cluster must classify as no_clusters.
	emptyRun := run
	emptyRun.BuildID = buildID + "-empty"
	emptyRun.Result = "ABORTED"
	emptyRun.DurationSeconds = 12
	emptyRun.BaseSHA = "sha-live-2"
	emptyRun.StartedAt = base.Add(30 * time.Minute)
	emptyRun.GCSPrefix = "gs://bucket/" + emptyRun.BuildID
	defer func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM prow_runs WHERE build_id = $1`, emptyRun.BuildID)
	}()
	if err := st.SaveRun(ctx, emptyRun, nil); err != nil {
		t.Fatalf("save empty run: %v", err)
	}

	filter := TrendFilter{Platform: platform, Days: 30}
	runFilter := RunFilter{Platform: platform, Days: 30}

	if summary, err := st.GetSummary(ctx, filter); err != nil {
		t.Errorf("GetSummary: %v", err)
	} else if len(summary.AvailableReleaseVersions) != 1 || summary.AvailableReleaseVersions[0] != "4.19" {
		t.Errorf("GetSummary release versions = %+v", summary.AvailableReleaseVersions)
	} else if summary.TotalRuns != 2 {
		t.Errorf("GetSummary total runs = %d, want 2", summary.TotalRuns)
	}
	res, err := st.GetTrendsWithMeta(ctx, filter)
	if err != nil {
		t.Fatalf("GetTrendsWithMeta: %v", err)
	}
	if len(res.Points) == 0 || len(res.Daily) == 0 {
		t.Errorf("trends returned no data: %+v", res)
	}
	for i := 1; i < len(res.Points); i++ {
		if res.Points[i].StartedAt.Before(res.Points[i-1].StartedAt) {
			t.Fatalf("trend points are not chronological at %d", i)
		}
	}
	if len(res.Daily[0].BaseSHAs) == 0 {
		t.Errorf("daily bucket missing base shas: %+v", res.Daily[0])
	}
	for _, b := range res.Daily {
		if b.Samples == 0 || b.P25Sec > b.P50Sec || b.P50Sec > b.P75Sec || b.P75Sec > b.P95Sec || b.MinSec > b.MaxSec {
			t.Errorf("daily bucket percentiles out of order: %+v", b)
		}
	}
	// Only runs that produced milestone rows can mark the trend chart, so the
	// no-cluster run's SHA must not appear here.
	if len(res.BaseSHAChanges) != 1 || res.BaseSHAChanges[0].BaseSHA != "sha-live-1" {
		t.Errorf("base sha changes = %+v, want single sha-live-1", res.BaseSHAChanges)
	}
	if res.Truncated || res.Total != len(res.Points) {
		t.Errorf("trends meta total=%d truncated=%v points=%d", res.Total, res.Truncated, len(res.Points))
	}
	if _, err := st.GetBreakdown(ctx, filter); err != nil {
		t.Errorf("GetBreakdown: %v", err)
	}
	if runs, total, err := st.ListRuns(ctx, runFilter); err != nil {
		t.Errorf("ListRuns: %v", err)
	} else if total != 2 || len(runs) != 2 {
		t.Errorf("ListRuns total=%d len=%d, want 2/2", total, len(runs))
	}
	releaseFiltered := runFilter
	releaseFiltered.ReleaseVersion = "4.19.0"
	if runs, total, err := st.ListRuns(ctx, releaseFiltered); err != nil {
		t.Errorf("ListRuns release filter: %v", err)
	} else if total != 1 || len(runs) != 1 || runs[0].BuildID != buildID {
		t.Errorf("ListRuns release filter total=%d runs=%+v", total, runs)
	}
	releaseMinor := runFilter
	releaseMinor.ReleaseVersion = "4.19"
	if runs, total, err := st.ListRuns(ctx, releaseMinor); err != nil {
		t.Errorf("ListRuns minor release filter: %v", err)
	} else if total != 1 || len(runs) != 1 || runs[0].BuildID != buildID {
		t.Errorf("ListRuns minor release filter total=%d runs=%+v", total, runs)
	}
	jobFiltered := runFilter
	jobFiltered.JobName = "periodic-livetest"
	if _, total, err := st.ListRuns(ctx, jobFiltered); err != nil {
		t.Errorf("ListRuns job filter: %v", err)
	} else if total != 2 {
		t.Errorf("ListRuns job filter total=%d, want 2", total)
	}
	wrongJob := runFilter
	wrongJob.JobName = "does-not-exist"
	if _, total, err := st.ListRuns(ctx, wrongJob); err != nil {
		t.Errorf("ListRuns wrong job filter: %v", err)
	} else if total != 0 {
		t.Errorf("ListRuns wrong job filter total=%d, want 0", total)
	}
	if _, err := st.GetRunDetail(ctx, buildID); err != nil {
		t.Errorf("GetRunDetail: %v", err)
	}
	if _, err := st.ListOpenMetricsSamples(ctx, 30, true, false); err != nil {
		t.Errorf("ListOpenMetricsSamples: %v", err)
	}
	// restart_reason and flapped are not part of parser.PodTiming yet (wired in
	// a later wave), so seed them directly to prove the SRE columns and filters
	// work end to end.
	if _, err := st.pool.Exec(ctx, `UPDATE pod_timings SET restart_reason = 'CrashLoopBackOff' WHERE build_id = $1 AND pod_name = 'kas-0'`, buildID); err != nil {
		t.Fatalf("seed restart reason: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `INSERT INTO pod_timings (build_id, platform, variant, cluster_name, component, pod_name, creation_time, restart_count, flapped) VALUES ($1, $2, 'default', 'c1', 'kube-apiserver', 'flapped-0', $3, 0, TRUE)`, buildID, platform, base); err != nil {
		t.Fatalf("seed flapped pod: %v", err)
	}
	podItems, err := st.GetPodBreakdown(ctx, filter)
	if err != nil {
		t.Errorf("GetPodBreakdown: %v", err)
	} else if len(podItems) != 2 {
		t.Errorf("GetPodBreakdown returned %d rows, want 2", len(podItems))
	} else {
		var kas *PodBreakdownItem
		for i := range podItems {
			if podItems[i].Component == "kube-apiserver" {
				kas = &podItems[i]
			}
		}
		if kas == nil {
			t.Errorf("GetPodBreakdown missing kube-apiserver item: %+v", podItems)
		} else if kas.Samples != 2 || kas.TopRestartReason != "CrashLoopBackOff" || kas.RestartRatePct != 50 {
			t.Errorf("kube-apiserver pod item = %+v, want samples=2 reason=CrashLoopBackOff rate=50", kas)
		}
	}
	excludeFlapped := filter
	excludeFlapped.ExcludeFlapped = true
	if podItems, err := st.GetPodBreakdown(ctx, excludeFlapped); err != nil {
		t.Errorf("GetPodBreakdown exclude flapped: %v", err)
	} else {
		for _, item := range podItems {
			if item.Component == "kube-apiserver" && item.Samples != 1 {
				t.Errorf("flapped pod not excluded: %+v", item)
			}
		}
	}
	if stats, _, err := st.GetTeardownStats(ctx, filter); err != nil {
		t.Errorf("GetTeardownStats: %v", err)
	} else if len(stats) != 1 || stats[0].Samples != 1 {
		t.Errorf("GetTeardownStats = %+v", stats)
	}
	if _, err := st.GetPRSamples(ctx, 0, false, false); err != nil {
		t.Errorf("GetPRSamples: %v", err)
	}
	if _, err := st.GetBaselineStats(ctx, 30, 0, false, true); err != nil {
		t.Errorf("GetBaselineStats: %v", err)
	}

	health, err := st.GetHealthStatus(ctx)
	if err != nil {
		t.Fatalf("GetHealthStatus: %v", err)
	}
	if !health.Healthy || health.TotalRuns == 0 {
		t.Errorf("health = %+v", health)
	}
	pr, err := st.GetPassRateStats(ctx, filter)
	if err != nil {
		t.Fatalf("GetPassRateStats: %v", err)
	}
	if pr.Total != 2 || pr.Success != 1 || pr.NoClusters != 1 {
		t.Errorf("pass rate = %+v", pr)
	}
	slow, err := st.GetSlowModeStats(ctx, filter, 100)
	if err != nil {
		t.Fatalf("GetSlowModeStats: %v", err)
	}
	if len(slow.Platforms) != 1 {
		t.Fatalf("slow mode platforms = %+v", slow.Platforms)
	}
	if got := slow.Platforms[0]; got.Total != 1 || got.SlowCount != 1 || got.SlowPct != 100 || got.P50Sec != 1600 {
		t.Errorf("slow mode summary = %+v", got)
	}
	if len(slow.Histogram) != 1 || slow.Histogram[0].BucketStartSec != 1600 || slow.Histogram[0].BucketEndSec != 1800 || slow.Histogram[0].Count != 1 {
		t.Errorf("slow mode histogram = %+v", slow.Histogram)
	}
	if len(slow.WorstRuns) != 1 || slow.WorstRuns[0].BuildID != buildID || slow.WorstRuns[0].SlowPct != 100 || slow.WorstRuns[0].ReleaseVersion != "4.19.0" || slow.WorstRuns[0].SpyglassURL == "" || slow.WorstRuns[0].MaxSec != 1600 {
		t.Errorf("slow mode worst runs = %+v", slow.WorstRuns)
	}
	waterfall, err := st.GetPhaseWaterfall(ctx, filter)
	if err != nil {
		t.Fatalf("GetPhaseWaterfall: %v", err)
	}
	if len(waterfall) != 6 {
		t.Fatalf("waterfall phases = %d, want 6: %+v", len(waterfall), waterfall)
	}
	wantDurations := []float64{100, 200, 300, 300, 300, 400}
	for i, want := range wantDurations {
		if got := waterfall[i].P50Sec; got != want || waterfall[i].P95Sec != want {
			t.Errorf("phase %d (%s) p50/p95 = %v/%v, want %v", waterfall[i].PhaseOrder, waterfall[i].PhaseName, got, waterfall[i].P95Sec, want)
		}
		if waterfall[i].Samples != 1 {
			t.Errorf("phase %d samples = %d, want 1", waterfall[i].PhaseOrder, waterfall[i].Samples)
		}
	}
	if waterfall[0].Plane != "control_plane" || waterfall[5].Plane != "data_plane" {
		t.Errorf("phase planes = %q/%q", waterfall[0].Plane, waterfall[5].Plane)
	}
	if variants, err := st.GetVariantStats(ctx, filter); err != nil {
		t.Errorf("GetVariantStats: %v", err)
	} else if len(variants) != 1 || variants[0].Variant != "default" || variants[0].P50Sec != 1600 {
		t.Errorf("GetVariantStats = %+v", variants)
	}
	if pm := st.PoolStats(); pm.MaxConns == 0 {
		t.Errorf("PoolStats = %+v", pm)
	}
}

// TestLiveScraperHeartbeat verifies that a recorded heartbeat advances the
// freshness timestamps returned by GetHealthStatus and GetSummary even when it
// is newer than every prow_runs.scraped_at (the quiet-period case).
func TestLiveScraperHeartbeat(t *testing.T) {
	dsn := os.Getenv("HCPPERF_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HCPPERF_TEST_DATABASE_URL not set; skipping live PostgreSQL check")
	}
	ctx := context.Background()
	st, err := NewPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	beat := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	if err := st.RecordScrapeHeartbeat(ctx, beat, 7, 0, 0); err != nil {
		t.Fatalf("RecordScrapeHeartbeat: %v", err)
	}
	// Upsert must be idempotent: a second write replaces the row, not duplicates.
	if err := st.RecordScrapeHeartbeat(ctx, beat, 9, 1, 0); err != nil {
		t.Fatalf("RecordScrapeHeartbeat (upsert): %v", err)
	}

	health, err := st.GetHealthStatus(ctx)
	if err != nil {
		t.Fatalf("GetHealthStatus: %v", err)
	}
	if health.LastScrapedAt == nil || !health.LastScrapedAt.Equal(beat) {
		t.Errorf("health.LastScrapedAt = %v, want heartbeat %v", health.LastScrapedAt, beat)
	}

	summary, err := st.GetSummary(ctx, TrendFilter{})
	if err != nil {
		t.Fatalf("GetSummary: %v", err)
	}
	if summary.LastScrapedAt == nil || !summary.LastScrapedAt.Equal(beat) {
		t.Errorf("summary.LastScrapedAt = %v, want heartbeat %v", summary.LastScrapedAt, beat)
	}
}
