package scraper

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/config"
	"github.com/hypershift-community/lifecycle-perf/internal/gcs"
	"github.com/hypershift-community/lifecycle-perf/internal/parser"
	"github.com/hypershift-community/lifecycle-perf/internal/promdump"
	"github.com/hypershift-community/lifecycle-perf/internal/store"
)

const testProwBaseURL = "https://prow.ci.openshift.org"

var testJob = config.JobConfig{
	Name:     "pull-ci-openshift-hypershift-main-e2e-v2-aws",
	Platform: "aws",
	Target:   "e2e-v2-aws",
	JobType:  "presubmit",
	Branch:   "main",
}

// gcsPrefixFor builds the bucket-relative prefix the scraper derives from a
// build's Spyglass link.
func gcsPrefixFor(buildID string) string {
	return gcsPrefixForJob(testJob, buildID)
}

// gcsPrefixForJob is gcsPrefixFor for an arbitrary job. Presubmit build paths
// embed the job name, so each job's builds live under a distinct prefix.
func gcsPrefixForJob(job config.JobConfig, buildID string) string {
	return "pr-logs/pull/openshift_hypershift/10395/" + job.Name + "/" + buildID
}

// testBuildForJob builds a BuildSummary whose Spyglass link points at buildID
// inside job's artifact tree.
func testBuildForJob(job config.JobConfig, buildID string) gcs.BuildSummary {
	b := testBuild(buildID)
	b.SpyglassLink = "/view/gs/test-platform-results/" + gcsPrefixForJob(job, buildID)
	return b
}

func testBuild(buildID string) gcs.BuildSummary {
	return gcs.BuildSummary{
		ID:           buildID,
		SpyglassLink: "/view/gs/test-platform-results/" + gcsPrefixFor(buildID),
		Started:      time.Date(2026, time.December, 2, 15, 0, 0, 0, time.UTC),
		Duration:     int64(35 * time.Minute),
		Result:       "SUCCESS",
		Refs: &gcs.ProwRefs{
			Org:     "openshift",
			Repo:    "hypershift",
			BaseRef: "main",
			BaseSHA: "base-sha-123",
			Pulls: []gcs.ProwPull{{
				Number: 10395,
				Author: "octocat",
				SHA:    "head-sha-456",
				Title:  "Add lifecycle metrics",
			}},
		},
	}
}

func testConfig() config.Config {
	return config.Config{
		ProwBaseURL: testProwBaseURL,
		MaxPages:    3,
		MaxBuilds:   50,
		Concurrency: 4,
		SkipPending: true,
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func dumpBaseFor(prefix, target string) string {
	return fmt.Sprintf("%s/artifacts/%s/dump/artifacts/", prefix, target)
}

// listBuildsCall records how the scraper invoked ListRecentBuilds.
type listBuildsCall struct {
	jobName   string
	jobType   string
	maxPages  int
	maxBuilds int
}

// fakeArtifactSource is an in-memory ArtifactSource. Every method is guarded by
// mu so concurrent scrape workers can share it safely under -race.
type fakeArtifactSource struct {
	mu sync.Mutex

	builds         []gcs.BuildSummary
	buildsErr      error
	buildsByJob    map[string][]gcs.BuildSummary
	buildsErrByJob map[string]error
	prefixes       map[string][]string
	prefixesErr    map[string]error
	objects        map[string][]string
	objectsErr     map[string]error
	objectData     map[string][]byte
	objectErr      map[string]error

	listBuildCalls []listBuildsCall
	prefixCalls    []string
	fetchCalls     []string
}

func newFakeArtifactSource() *fakeArtifactSource {
	return &fakeArtifactSource{
		buildsByJob:    make(map[string][]gcs.BuildSummary),
		buildsErrByJob: make(map[string]error),
		prefixes:       make(map[string][]string),
		prefixesErr:    make(map[string]error),
		objects:        make(map[string][]string),
		objectsErr:     make(map[string]error),
		objectData:     make(map[string][]byte),
		objectErr:      make(map[string]error),
	}
}

func (f *fakeArtifactSource) ListRecentBuilds(_ context.Context, jobName, jobType string, maxPages, maxBuilds int) ([]gcs.BuildSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.listBuildCalls = append(f.listBuildCalls, listBuildsCall{
		jobName:   jobName,
		jobType:   jobType,
		maxPages:  maxPages,
		maxBuilds: maxBuilds,
	})
	if err := f.buildsErrByJob[jobName]; err != nil {
		return nil, err
	}
	if builds, ok := f.buildsByJob[jobName]; ok {
		return append([]gcs.BuildSummary(nil), builds...), nil
	}
	if f.buildsErr != nil {
		return nil, f.buildsErr
	}
	return append([]gcs.BuildSummary(nil), f.builds...), nil
}

func (f *fakeArtifactSource) ListPrefixes(_ context.Context, prefix string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.prefixCalls = append(f.prefixCalls, prefix)
	if err := f.prefixesErr[prefix]; err != nil {
		return nil, err
	}
	return append([]string(nil), f.prefixes[prefix]...), nil
}

func (f *fakeArtifactSource) ListObjects(_ context.Context, prefix string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := f.objectsErr[prefix]; err != nil {
		return nil, err
	}
	return append([]string(nil), f.objects[prefix]...), nil
}

func (f *fakeArtifactSource) FetchObject(_ context.Context, objectPath string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.fetchCalls = append(f.fetchCalls, objectPath)
	if err := f.objectErr[objectPath]; err != nil {
		return nil, err
	}
	raw, ok := f.objectData[objectPath]
	if !ok {
		return nil, gcs.ErrNotFound
	}
	return append([]byte(nil), raw...), nil
}

func (f *fakeArtifactSource) listBuildCallsSnapshot() []listBuildsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]listBuildsCall(nil), f.listBuildCalls...)
}

func (f *fakeArtifactSource) prefixCallsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.prefixCalls...)
}

func (f *fakeArtifactSource) fetchCallsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.fetchCalls...)
}

// fakeRunStore implements only the scraper's RunStore surface. Embedding the
// store.Store interface keeps the unused dashboard methods out of the fake
// while still satisfying the type accepted by New.
type fakeRunStore struct {
	store.Store

	mu           sync.Mutex
	existing     map[string]bool
	hasBuildErr  error
	saveErr      error
	promSaveErr  error
	runs         map[string]store.RunRecord
	clusters     map[string][]parser.ClusterTiming
	promObs      map[string][]promdump.Observation
	promHist     map[string][]promdump.Histogram
	podTimings   []savedPodTimings
	teardowns    map[string][]parser.TeardownTiming
	hasBuildIDs  []string
	heartbeats   []recordedHeartbeat
	heartbeatErr error
}

// recordedHeartbeat captures one RecordScrapeHeartbeat call so tests can assert
// the heartbeat was (or was not) written and with which counters.
type recordedHeartbeat struct {
	at         time.Time
	discovered int
	scraped    int
	failed     int
}

// savedPodTimings records one SavePodTimings call so tests can assert which
// pods were persisted for which cluster.
type savedPodTimings struct {
	buildID     string
	platform    string
	variant     string
	clusterName string
	pods        []parser.PodTiming
}

func newFakeRunStore() *fakeRunStore {
	return &fakeRunStore{
		existing:  make(map[string]bool),
		runs:      make(map[string]store.RunRecord),
		clusters:  make(map[string][]parser.ClusterTiming),
		promObs:   make(map[string][]promdump.Observation),
		promHist:  make(map[string][]promdump.Histogram),
		teardowns: make(map[string][]parser.TeardownTiming),
	}
}

func (f *fakeRunStore) HasBuild(_ context.Context, buildID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.hasBuildIDs = append(f.hasBuildIDs, buildID)
	if f.hasBuildErr != nil {
		return false, f.hasBuildErr
	}
	return f.existing[buildID], nil
}

func (f *fakeRunStore) SaveRun(_ context.Context, run store.RunRecord, clusters []parser.ClusterTiming) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.saveErr != nil {
		return f.saveErr
	}
	f.runs[run.BuildID] = run
	f.clusters[run.BuildID] = append([]parser.ClusterTiming(nil), clusters...)
	return nil
}

func (f *fakeRunStore) SavePromObservations(_ context.Context, buildID string, obs []promdump.Observation) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.promSaveErr != nil {
		return f.promSaveErr
	}
	f.promObs[buildID] = append([]promdump.Observation(nil), obs...)
	return nil
}

func (f *fakeRunStore) SavePromHistograms(_ context.Context, buildID string, hists []promdump.Histogram) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.promHist[buildID] = append([]promdump.Histogram(nil), hists...)
	return nil
}

func (f *fakeRunStore) SavePodTimings(_ context.Context, buildID, platform, variant, clusterName string, pods []parser.PodTiming) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.podTimings = append(f.podTimings, savedPodTimings{
		buildID:     buildID,
		platform:    platform,
		variant:     variant,
		clusterName: clusterName,
		pods:        append([]parser.PodTiming(nil), pods...),
	})
	return nil
}

func (f *fakeRunStore) SaveTeardownTimings(_ context.Context, buildID string, teardowns []parser.TeardownTiming) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.teardowns[buildID] = append([]parser.TeardownTiming(nil), teardowns...)
	return nil
}

func (f *fakeRunStore) RecordScrapeHeartbeat(_ context.Context, at time.Time, discovered, scraped, failed int) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.heartbeatErr != nil {
		return f.heartbeatErr
	}
	f.heartbeats = append(f.heartbeats, recordedHeartbeat{
		at:         at,
		discovered: discovered,
		scraped:    scraped,
		failed:     failed,
	})
	return nil
}

func (f *fakeRunStore) heartbeatSnapshot() []recordedHeartbeat {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedHeartbeat(nil), f.heartbeats...)
}

func (f *fakeRunStore) snapshot() (map[string]store.RunRecord, map[string][]parser.ClusterTiming) {
	f.mu.Lock()
	defer f.mu.Unlock()

	runs := make(map[string]store.RunRecord, len(f.runs))
	for k, v := range f.runs {
		runs[k] = v
	}
	clusters := make(map[string][]parser.ClusterTiming, len(f.clusters))
	for k, v := range f.clusters {
		clusters[k] = append([]parser.ClusterTiming(nil), v...)
	}
	return runs, clusters
}

func (f *fakeRunStore) snapshotClusters() map[string][]parser.ClusterTiming {
	_, clusters := f.snapshot()
	return clusters
}

func (f *fakeRunStore) hasBuildSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.hasBuildIDs...)
}

func (f *fakeRunStore) podTimingsSnapshot() []savedPodTimings {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]savedPodTimings, len(f.podTimings))
	for i, pt := range f.podTimings {
		out[i] = pt
		out[i].pods = append([]parser.PodTiming(nil), pt.pods...)
	}
	return out
}

func (f *fakeRunStore) teardownsSnapshot() map[string][]parser.TeardownTiming {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make(map[string][]parser.TeardownTiming, len(f.teardowns))
	for k, v := range f.teardowns {
		out[k] = append([]parser.TeardownTiming(nil), v...)
	}
	return out
}

func (f *fakeRunStore) promObservationsSnapshot() map[string][]promdump.Observation {
	f.mu.Lock()
	defer f.mu.Unlock()

	obs := make(map[string][]promdump.Observation, len(f.promObs))
	for k, v := range f.promObs {
		obs[k] = append([]promdump.Observation(nil), v...)
	}
	return obs
}

func (f *fakeRunStore) promHistogramsSnapshot() map[string][]promdump.Histogram {
	f.mu.Lock()
	defer f.mu.Unlock()

	hists := make(map[string][]promdump.Histogram, len(f.promHist))
	for k, v := range f.promHist {
		hists[k] = append([]promdump.Histogram(nil), v...)
	}
	return hists
}

type variantFixture struct {
	dir  string // dump artifact directory, e.g. "public-114c483186/"
	name string // HostedCluster and NodePool resource name
}

// addBuildArtifacts registers one dump directory per variant, each containing a
// HostedCluster and a NodePool YAML object.
func addBuildArtifacts(src *fakeArtifactSource, prefix, target string, variants ...variantFixture) {
	base := dumpBaseFor(prefix, target)
	for _, v := range variants {
		dir := v.dir
		if !strings.HasSuffix(dir, "/") {
			dir += "/"
		}
		variantPrefix := base + dir
		src.prefixes[base] = append(src.prefixes[base], variantPrefix)

		resPrefix := variantPrefix + "namespaces/clusters/hypershift.openshift.io/"
		hcObj := resPrefix + "clusters/hostedclusters/hypershift.openshift.io/" + v.name + ".yaml"
		npObj := resPrefix + "clusters/nodepools/hypershift.openshift.io/" + v.name + ".yaml"
		src.objects[resPrefix] = append(src.objects[resPrefix], hcObj, npObj)
		src.objectData[hcObj] = hostedClusterYAML(v.name)
		src.objectData[npObj] = nodePoolYAML(v.name)
	}
}

func hostedClusterYAML(name string) []byte {
	return hostedClusterYAMLPlatform(name, "Azure")
}

func hostedClusterYAMLPlatform(name, platform string) []byte {
	return []byte(fmt.Sprintf(`
metadata:
  name: %s
  namespace: clusters
  creationTimestamp: "2026-12-02T15:24:28Z"
spec:
  controllerAvailabilityPolicy: SingleReplica
  platform:
    type: %s
status:
  conditions:
  - type: InfrastructureReady
    status: "True"
    lastTransitionTime: "2026-12-02T15:25:48Z"
  - type: Available
    status: "True"
    lastTransitionTime: "2026-12-02T15:32:41Z"
  version:
    history:
    - state: Completed
      startedTime: "2026-12-02T15:29:46Z"
      completionTime: "2026-12-02T15:37:46Z"
      version: "5.2.0"
  controlPlaneVersion:
    history:
    - state: Completed
      startedTime: "2026-12-02T15:24:32Z"
      completionTime: "2026-12-02T15:34:02Z"
      version: "5.2.0"
`, name, platform))
}

func nodePoolYAML(name string) []byte {
	return []byte(fmt.Sprintf(`
metadata:
  name: %s
  namespace: clusters
  creationTimestamp: "2026-12-02T15:24:28Z"
spec:
  clusterName: %s
  replicas: 2
status:
  conditions:
  - type: AllMachinesReady
    status: "True"
    lastTransitionTime: "2026-12-02T15:34:21Z"
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T15:34:21Z"
`, name, name))
}

func requireFloatPtr(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, want)
	}
	if *got != want {
		t.Errorf("%s = %v, want %v", name, *got, want)
	}
}

func requireMilestone(t *testing.T, ct parser.ClusterTiming, kind, milestone string) {
	t.Helper()
	for _, m := range ct.Milestones {
		if m.ResourceKind == kind && m.Milestone == milestone {
			return
		}
	}
	t.Errorf("cluster %s: missing milestone %s/%s", ct.ClusterName, kind, milestone)
}

func TestScrapeJobSkipsPendingBuilds(t *testing.T) {
	ctx := context.Background()
	pending := testBuild("pending-1")
	pending.Result = "pending" // Prow casing varies; the match is case-insensitive.

	t.Run("skipPendingEnabled", func(t *testing.T) {
		src := newFakeArtifactSource()
		src.builds = []gcs.BuildSummary{pending}
		st := newFakeRunStore()

		stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(ctx, testJob)
		if err != nil {
			t.Fatalf("ScrapeJob returned error: %v", err)
		}
		if stats.Discovered != 1 || stats.Skipped != 1 || stats.Scraped != 0 {
			t.Errorf("stats = %+v, want Discovered=1 Skipped=1 Scraped=0", stats)
		}
		if calls := src.prefixCallsSnapshot(); len(calls) != 0 {
			t.Errorf("pending build triggered %d GCS list calls, want 0", len(calls))
		}
		if runs, _ := st.snapshot(); len(runs) != 0 {
			t.Errorf("saved %d runs for a pending build, want 0", len(runs))
		}
	})

	t.Run("skipPendingDisabled", func(t *testing.T) {
		src := newFakeArtifactSource()
		src.builds = []gcs.BuildSummary{pending}
		st := newFakeRunStore()
		cfg := testConfig()
		cfg.SkipPending = false

		stats, err := New(src, st, cfg, testLogger()).ScrapeJob(ctx, testJob)
		if err != nil {
			t.Fatalf("ScrapeJob returned error: %v", err)
		}
		if stats.Skipped != 0 || stats.Scraped != 1 {
			t.Errorf("stats = %+v, want Skipped=0 Scraped=1", stats)
		}
		runs, _ := st.snapshot()
		if len(runs) != 1 {
			t.Errorf("saved %d runs, want 1", len(runs))
		}
	})
}

func TestScrapeJobSkipsAlreadyScrapedBuilds(t *testing.T) {
	const buildID = "build-done"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	st := newFakeRunStore()
	st.existing[buildID] = true

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Discovered != 1 || stats.Skipped != 1 || stats.Scraped != 0 {
		t.Errorf("stats = %+v, want Discovered=1 Skipped=1 Scraped=0", stats)
	}
	if calls := src.prefixCallsSnapshot(); len(calls) != 0 {
		t.Errorf("already-scraped build triggered %d GCS list calls, want 0", len(calls))
	}
	if runs, _ := st.snapshot(); len(runs) != 0 {
		t.Errorf("saved %d runs for an already-scraped build, want 0", len(runs))
	}
	if ids := st.hasBuildSnapshot(); len(ids) != 1 || ids[0] != buildID {
		t.Errorf("HasBuild calls = %v, want [%s]", ids, buildID)
	}
}

func TestScrapeJobSkipsBuildWithoutGCSPrefix(t *testing.T) {
	build := testBuild("build-no-link")
	build.SpyglassLink = "https://example.com/not-a-spyglass-link"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{build}
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Skipped != 1 || stats.Scraped != 0 {
		t.Errorf("stats = %+v, want Skipped=1 Scraped=0", stats)
	}
	if ids := st.hasBuildSnapshot(); len(ids) != 0 {
		t.Errorf("HasBuild calls = %v, want none for a build without a GCS prefix", ids)
	}
}

func TestScrapeJobScrapesMultiVariantBuild(t *testing.T) {
	const buildID = "build-multi"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: "public-a9258745dd"},
		variantFixture{dir: "oauth-lb-private-a9258745dd/", name: "oauth-lb-private-a9258745dd"},
	)
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Discovered != 1 || stats.Scraped != 1 || stats.Clusters != 2 || stats.Skipped != 0 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Discovered=1 Scraped=1 Clusters=2 Skipped=0 Failed=0", stats)
	}

	calls := src.listBuildCallsSnapshot()
	if len(calls) != 1 {
		t.Fatalf("ListRecentBuilds calls = %d, want 1", len(calls))
	}
	if calls[0].jobName != testJob.Name || calls[0].jobType != testJob.JobType {
		t.Errorf("ListRecentBuilds args = %+v, want job %q type %q", calls[0], testJob.Name, testJob.JobType)
	}
	if calls[0].maxPages != 3 || calls[0].maxBuilds != 50 {
		t.Errorf("ListRecentBuilds limits = %d pages/%d builds, want 3/50", calls[0].maxPages, calls[0].maxBuilds)
	}

	runs, clustersByBuild := st.snapshot()
	rec, ok := runs[buildID]
	if !ok {
		t.Fatalf("no run saved for build %s", buildID)
	}
	if rec.BuildID != buildID || rec.JobName != testJob.Name || rec.JobType != testJob.JobType {
		t.Errorf("run identity = %+v, want build %s job %s type %s", rec, buildID, testJob.Name, testJob.JobType)
	}
	if rec.Platform != testJob.Platform || rec.Branch != testJob.Branch || rec.Result != "SUCCESS" {
		t.Errorf("run metadata = platform %q branch %q result %q, want %q/%q/SUCCESS",
			rec.Platform, rec.Branch, rec.Result, testJob.Platform, testJob.Branch)
	}
	if want := time.Date(2026, time.December, 2, 15, 0, 0, 0, time.UTC); !rec.StartedAt.Equal(want) {
		t.Errorf("StartedAt = %v, want %v", rec.StartedAt, want)
	}
	if rec.DurationSeconds != 2100 {
		t.Errorf("DurationSeconds = %v, want 2100", rec.DurationSeconds)
	}
	if want := testProwBaseURL + "/view/gs/test-platform-results/" + gcsPrefixFor(buildID); rec.SpyglassURL != want {
		t.Errorf("SpyglassURL = %q, want %q", rec.SpyglassURL, want)
	}
	if rec.GCSPrefix != gcsPrefixFor(buildID) {
		t.Errorf("GCSPrefix = %q, want %q", rec.GCSPrefix, gcsPrefixFor(buildID))
	}
	if rec.ClusterCount != 2 {
		t.Errorf("ClusterCount = %d, want 2", rec.ClusterCount)
	}
	if rec.BaseSHA != "base-sha-123" || rec.HeadSHA != "head-sha-456" {
		t.Errorf("SHAs = base %q head %q, want base-sha-123/head-sha-456", rec.BaseSHA, rec.HeadSHA)
	}
	if rec.PRNumber == nil || *rec.PRNumber != 10395 {
		t.Fatalf("PRNumber = %v, want 10395", rec.PRNumber)
	}
	if rec.PRAuthor != "octocat" || rec.PRTitle != "Add lifecycle metrics" {
		t.Errorf("PR metadata = author %q title %q", rec.PRAuthor, rec.PRTitle)
	}

	clusters := clustersByBuild[buildID]
	if len(clusters) != 2 {
		t.Fatalf("saved %d clusters, want 2", len(clusters))
	}
	sort.Slice(clusters, func(i, j int) bool { return clusters[i].Variant < clusters[j].Variant })

	want := []struct {
		variant string
		name    string
	}{
		{variant: "oauth-lb-private", name: "oauth-lb-private-a9258745dd"},
		{variant: "public", name: "public-a9258745dd"},
	}
	for i, w := range want {
		ct := clusters[i]
		if ct.Variant != w.variant {
			t.Errorf("cluster[%d].Variant = %q, want %q", i, ct.Variant, w.variant)
		}
		if ct.ClusterName != w.name {
			t.Errorf("cluster[%d].ClusterName = %q, want %q", i, ct.ClusterName, w.name)
		}
		if ct.Platform != "azure" {
			t.Errorf("cluster[%d].Platform = %q, want azure", i, ct.Platform)
		}
		if wantCreated := time.Date(2026, time.December, 2, 15, 24, 28, 0, time.UTC); !ct.CreationTime.Equal(wantCreated) {
			t.Errorf("cluster[%d].CreationTime = %v, want %v", i, ct.CreationTime, wantCreated)
		}
		requireFloatPtr(t, fmt.Sprintf("cluster[%d].InitialVersionReadySec", i), ct.InitialVersionReadySec, 798)
		requireFloatPtr(t, fmt.Sprintf("cluster[%d].ControlPlaneReadySec", i), ct.ControlPlaneReadySec, 574)
		requireFloatPtr(t, fmt.Sprintf("cluster[%d].NodePoolReadySec", i), ct.NodePoolReadySec, 593)
		requireMilestone(t, ct, "HostedCluster", "InitialVersionRollout")
		requireMilestone(t, ct, "NodePool", "Ready")
		requireMilestone(t, ct, "HostedCluster", "Available")
	}

	if fetched := len(src.fetchCallsSnapshot()); fetched != 7 {
		t.Errorf("FetchObject calls = %d, want 7 (one HostedCluster + one NodePool per variant, the destroy-guests probe, and the .json + .json.gz metrics dump probes)", fetched)
	}
}

func TestScrapeJobMissingDumpDirectory(t *testing.T) {
	const buildID = "build-no-dump"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	src.prefixesErr[dumpBaseFor(gcsPrefixFor(buildID), testJob.Target)] = gcs.ErrNotFound
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error for a missing dump directory: %v", err)
	}
	if stats.Scraped != 1 || stats.Clusters != 0 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Clusters=0 Failed=0", stats)
	}

	runs, clustersByBuild := st.snapshot()
	rec, ok := runs[buildID]
	if !ok {
		t.Fatalf("run %s was not recorded despite a missing dump directory", buildID)
	}
	if rec.ClusterCount != 0 {
		t.Errorf("ClusterCount = %d, want 0", rec.ClusterCount)
	}
	if len(clustersByBuild[buildID]) != 0 {
		t.Errorf("saved %d clusters, want 0", len(clustersByBuild[buildID]))
	}
}

func TestScrapeJobCountsFailedBuilds(t *testing.T) {
	const buildID = "build-broken"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	src.prefixesErr[dumpBaseFor(gcsPrefixFor(buildID), testJob.Target)] = errors.New("gcs unavailable")
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Failed != 1 || stats.Scraped != 0 || stats.Clusters != 0 {
		t.Errorf("stats = %+v, want Failed=1 Scraped=0 Clusters=0", stats)
	}
	if runs, _ := st.snapshot(); len(runs) != 0 {
		t.Errorf("saved %d runs for a failed build, want 0", len(runs))
	}
}

func TestScrapeJobCountsSaveFailures(t *testing.T) {
	const buildID = "build-save-fails"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	st := newFakeRunStore()
	st.saveErr = errors.New("database unavailable")

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Failed != 1 || stats.Scraped != 0 {
		t.Errorf("stats = %+v, want Failed=1 Scraped=0", stats)
	}
}

func TestScrapeJobReturnsListBuildsError(t *testing.T) {
	src := newFakeArtifactSource()
	src.buildsErr = errors.New("prow unavailable")
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err == nil {
		t.Fatal("ScrapeJob returned nil error, want build-listing failure")
	}
	if stats.Discovered != 0 {
		t.Errorf("Discovered = %d, want 0", stats.Discovered)
	}
}

func TestScrapeJobConcurrentWorkers(t *testing.T) {
	const (
		buildCount = 24
		workers    = 8
	)

	src := newFakeArtifactSource()
	for i := 0; i < buildCount; i++ {
		buildID := fmt.Sprintf("build-%02d", i)
		src.builds = append(src.builds, testBuild(buildID))
		addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
			variantFixture{dir: "public-114c483186/", name: "public-" + buildID},
		)
	}
	st := newFakeRunStore()
	cfg := testConfig()
	cfg.Concurrency = workers

	stats, err := New(src, st, cfg, testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Discovered != buildCount || stats.Scraped != buildCount || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Discovered=%d Scraped=%d Failed=0", stats, buildCount, buildCount)
	}
	if stats.Clusters != buildCount {
		t.Errorf("Clusters = %d, want %d", stats.Clusters, buildCount)
	}

	runs, clustersByBuild := st.snapshot()
	if len(runs) != buildCount {
		t.Fatalf("saved %d runs, want %d", len(runs), buildCount)
	}
	for i := 0; i < buildCount; i++ {
		buildID := fmt.Sprintf("build-%02d", i)
		rec, ok := runs[buildID]
		if !ok {
			t.Errorf("run %s was not saved", buildID)
			continue
		}
		if rec.ClusterCount != 1 || len(clustersByBuild[buildID]) != 1 {
			t.Errorf("run %s recorded %d clusters (%d saved), want 1", buildID, rec.ClusterCount, len(clustersByBuild[buildID]))
		}
		if got := clustersByBuild[buildID][0].ClusterName; got != "public-"+buildID {
			t.Errorf("run %s cluster name = %q, want public-%s", buildID, got, buildID)
		}
	}
}

// queryRangePayload is a Prometheus query_range response carrying two tracked
// series for a single cluster.
func queryRangePayload() []byte {
	return []byte(`{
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
					"values": [[1700000000, "120"], [1700000060, "300.5"]]
				},
				{
					"metric": {
						"__name__": "hypershift_cluster_initial_rolling_out_duration_seconds",
						"exported_namespace": "clusters",
						"namespace": "hypershift",
						"name": "public-a9258745dd"
					},
					"values": [[1700000000, "42"]]
				},
				{
					"metric": {
						"__name__": "hypershift_hosted_cluster_transition_seconds_bucket",
						"exported_namespace": "clusters",
						"condition": "Available",
						"le": "600",
						"pod": "hypershift-operator-0"
					},
					"values": [[1700000000, "2"]]
				},
				{
					"metric": {
						"__name__": "hypershift_hosted_cluster_transition_seconds_bucket",
						"exported_namespace": "clusters",
						"condition": "Available",
						"le": "+Inf",
						"pod": "hypershift-operator-0"
					},
					"values": [[1700000000, "2"]]
				},
				{
					"metric": {
						"__name__": "hypershift_hosted_cluster_transition_seconds_count",
						"exported_namespace": "clusters",
						"condition": "Available",
						"pod": "hypershift-operator-0"
					},
					"values": [[1700000000, "2"]]
				},
				{
					"metric": {
						"__name__": "hypershift_hosted_cluster_transition_seconds_sum",
						"exported_namespace": "clusters",
						"condition": "Available",
						"pod": "hypershift-operator-0"
					},
					"values": [[1700000000, "300"]]
				}
			]
		}
	}`)
}

// gzippedQueryRange builds a gzip-compressed Prometheus query_range response.
func gzippedQueryRange(t *testing.T) []byte {
	t.Helper()

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(queryRangePayload()); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestScrapeJobWithoutPrometheusMetricsDump(t *testing.T) {
	const buildID = "build-no-prom-dump"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: "public-a9258745dd"},
	)
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error for a missing metrics dump: %v", err)
	}
	if stats.Scraped != 1 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Failed=0", stats)
	}

	if runs, _ := st.snapshot(); len(runs) != 1 {
		t.Errorf("saved %d runs, want 1", len(runs))
	}
	if obs := st.promObservationsSnapshot()[buildID]; len(obs) != 0 {
		t.Errorf("saved %d prom observations for a missing metrics dump, want 0", len(obs))
	}
	if hists := st.promHistogramsSnapshot()[buildID]; len(hists) != 0 {
		t.Errorf("saved %d prom histograms for a missing metrics dump, want 0", len(hists))
	}

	candidates := promMetricsObjectPaths(gcsPrefixFor(buildID), testJob.Target)
	probed := make(map[string]bool)
	for _, obj := range src.fetchCallsSnapshot() {
		probed[obj] = true
	}
	for _, want := range candidates {
		if !probed[want] {
			t.Errorf("scraper did not probe metrics dump %q", want)
		}
	}
}

func TestScrapeJobImportsPrometheusMetricsDump(t *testing.T) {
	tests := []struct {
		name string
		raw  func(*testing.T) []byte
	}{
		{name: "plain JSON", raw: func(*testing.T) []byte { return queryRangePayload() }},
		{name: "gzipped content served at .json", raw: gzippedQueryRange},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const buildID = "build-prom-dump"

			src := newFakeArtifactSource()
			src.builds = []gcs.BuildSummary{testBuild(buildID)}
			addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
				variantFixture{dir: "public-114c483186/", name: "public-a9258745dd"},
			)
			src.objectData[promMetricsObjectPaths(gcsPrefixFor(buildID), testJob.Target)[0]] = tc.raw(t)
			st := newFakeRunStore()

			stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
			if err != nil {
				t.Fatalf("ScrapeJob returned error: %v", err)
			}
			if stats.Scraped != 1 || stats.Failed != 0 {
				t.Errorf("stats = %+v, want Scraped=1 Failed=0", stats)
			}

			assertPromObservations(t, st.promObservationsSnapshot()[buildID])
			assertPromHistograms(t, st.promHistogramsSnapshot()[buildID])
		})
	}
}

func TestScrapeJobImportsPrometheusMetricsDumpFallback(t *testing.T) {
	const buildID = "build-prom-dump-fallback"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: "public-a9258745dd"},
	)
	// Primary .json is absent -> FakeArtifactSource returns gcs.ErrNotFound; the
	// .json.gz fallback carries the data.
	candidates := promMetricsObjectPaths(gcsPrefixFor(buildID), testJob.Target)
	src.objectData[candidates[1]] = gzippedQueryRange(t)
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Scraped != 1 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Failed=0", stats)
	}

	obs := st.promObservationsSnapshot()[buildID]
	if len(obs) != 2 {
		t.Fatalf("saved %d prom observations, want 2", len(obs))
	}
	assertPromObservations(t, obs)
	if hists := st.promHistogramsSnapshot()[buildID]; len(hists) != 1 {
		t.Fatalf("saved %d prom histograms, want 1", len(hists))
	}
}

func TestScrapeJobPrometheusMetricsDumpNonNotFoundError(t *testing.T) {
	const buildID = "build-prom-dump-err"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: "public-a9258745dd"},
	)
	candidates := promMetricsObjectPaths(gcsPrefixFor(buildID), testJob.Target)
	// A non-not-found error on the primary must be warned about, must not fail
	// the scrape, and must not fall through to the .gz fallback.
	src.objectErr[candidates[0]] = errors.New("permission denied")
	src.objectData[candidates[1]] = gzippedQueryRange(t)
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Scraped != 1 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Failed=0", stats)
	}
	if runs, _ := st.snapshot(); len(runs) != 1 {
		t.Errorf("saved %d runs, want 1", len(runs))
	}
	if obs := st.promObservationsSnapshot()[buildID]; len(obs) != 0 {
		t.Errorf("saved %d prom observations, want 0 (no fallback on non-not-found error)", len(obs))
	}
	if hists := st.promHistogramsSnapshot()[buildID]; len(hists) != 0 {
		t.Errorf("saved %d prom histograms, want 0 (no fallback on non-not-found error)", len(hists))
	}
	for _, obj := range src.fetchCallsSnapshot() {
		if obj == candidates[1] {
			t.Errorf("scraper fell through to fallback %q after a non-not-found error", obj)
		}
	}
}

// assertPromHistograms checks the single HostedCluster transition histogram
// produced by queryRangePayload.
func assertPromHistograms(t *testing.T, hists []promdump.Histogram) {
	t.Helper()

	if len(hists) != 1 {
		t.Fatalf("saved %d prom histograms, want 1", len(hists))
	}
	h := hists[0]
	if h.MetricName != "hypershift_hosted_cluster_transition_seconds" {
		t.Errorf("histogram MetricName = %q, want hosted_cluster_transition", h.MetricName)
	}
	if h.ResourceKind != "HostedCluster" || h.Condition != "Available" {
		t.Errorf("histogram kind/condition = %q/%q, want HostedCluster/Available", h.ResourceKind, h.Condition)
	}
	if h.SampleCount != 2 || h.SampleSum != 300 {
		t.Errorf("histogram count/sum = %d/%v, want 2/300", h.SampleCount, h.SampleSum)
	}
	if len(h.Buckets) != 1 || h.Buckets[0].LE != 600 || h.Buckets[0].Count != 2 {
		t.Errorf("histogram buckets = %+v, want one le=600 count=2 bucket", h.Buckets)
	}
}

// assertPromObservations checks the two observations produced by
// queryRangePayload, including the exported_namespace label resolution.
func assertPromObservations(t *testing.T, obs []promdump.Observation) {
	t.Helper()

	if len(obs) != 2 {
		t.Fatalf("saved %d prom observations, want 2", len(obs))
	}

	byMetric := make(map[string]promdump.Observation, len(obs))
	for _, o := range obs {
		byMetric[o.MetricName] = o
	}

	available, ok := byMetric["hypershift_cluster_waiting_initial_availability_duration_seconds"]
	if !ok {
		t.Fatalf("missing availability observation, got metrics %v", byMetric)
	}
	if available.ValueSeconds != 300.5 {
		t.Errorf("availability ValueSeconds = %v, want 300.5 (max sample)", available.ValueSeconds)
	}
	if want := time.Unix(1700000060, 0).UTC(); !available.ObservedAt.Equal(want) {
		t.Errorf("availability ObservedAt = %v, want %v", available.ObservedAt, want)
	}
	if available.Condition != "Available" || available.ResourceKind != "HostedCluster" {
		t.Errorf("availability condition/kind = %q/%q, want Available/HostedCluster", available.Condition, available.ResourceKind)
	}

	rollout, ok := byMetric["hypershift_cluster_initial_rolling_out_duration_seconds"]
	if !ok {
		t.Fatalf("missing initial rollout observation, got metrics %v", byMetric)
	}
	if rollout.ValueSeconds != 42 {
		t.Errorf("rollout ValueSeconds = %v, want 42", rollout.ValueSeconds)
	}
	if rollout.Condition != "InitialVersionRollout" || rollout.ResourceKind != "HostedCluster" {
		t.Errorf("rollout condition/kind = %q/%q, want InitialVersionRollout/HostedCluster", rollout.Condition, rollout.ResourceKind)
	}

	for _, o := range obs {
		if o.ClusterNamespace != "clusters" {
			t.Errorf("%s ClusterNamespace = %q, want clusters", o.MetricName, o.ClusterNamespace)
		}
		if o.ClusterName != "public-a9258745dd" {
			t.Errorf("%s ClusterName = %q, want public-a9258745dd", o.MetricName, o.ClusterName)
		}
		if o.Variant != "public" {
			t.Errorf("%s Variant = %q, want public", o.MetricName, o.Variant)
		}
	}
}

// addPodArtifacts registers control-plane pod YAMLs under a variant's cluster
// pod directory. Only objects in podYAMLs are recorded; callers pick which pods
// exist so filtering can be exercised.
func addPodArtifacts(src *fakeArtifactSource, prefix, target, dumpDir, clusterName string, podYAMLs map[string]string) {
	if !strings.HasSuffix(dumpDir, "/") {
		dumpDir += "/"
	}
	addPodArtifactsIn(src, dumpBaseFor(prefix, target)+dumpDir, clusterName, podYAMLs)
}

// addPodArtifactsIn registers control-plane pod YAMLs directly inside a dump
// directory that already ends in "/".
func addPodArtifactsIn(src *fakeArtifactSource, dumpDir, clusterName string, podYAMLs map[string]string) {
	addPodArtifactsInNamespace(src, dumpDir, "clusters-"+clusterName, podYAMLs)
}

// addPodArtifactsInNamespace registers control-plane pod YAMLs under an explicit
// control-plane namespace: clusters-<name> for v2/v1-dump builds and
// e2e-clusters-<id>-<name> for legacy e2e builds.
func addPodArtifactsInNamespace(src *fakeArtifactSource, dumpDir, podNamespace string, podYAMLs map[string]string) {
	podPrefix := dumpDir + "namespaces/" + podNamespace + "/core/pods/"
	for name, raw := range podYAMLs {
		obj := podPrefix + name + ".yaml"
		src.objects[podPrefix] = append(src.objects[podPrefix], obj)
		src.objectData[obj] = []byte(raw)
	}
}

// podYAML is a minimal core/v1 Pod dump with the fields ParsePodTiming reads.
func podYAML(name string) string {
	return fmt.Sprintf(`
metadata:
  name: %s
  namespace: clusters-public-a9258745dd
  creationTimestamp: "2026-12-02T15:24:30Z"
  labels:
    app: %s
status:
  conditions:
  - type: PodScheduled
    status: "True"
    lastTransitionTime: "2026-12-02T15:24:35Z"
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T15:26:30Z"
`, name, name)
}

func TestScrapeJobCollectsControlPlanePodTimings(t *testing.T) {
	const buildID = "build-pods"
	const clusterName = "public-a9258745dd"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: clusterName},
	)
	addPodArtifacts(src, gcsPrefixFor(buildID), testJob.Target, "public-114c483186/", clusterName, map[string]string{
		"kube-apiserver-abc":  podYAML("kube-apiserver-abc"),
		"etcd-0":              podYAML("etcd-0"),
		"some-catalog-pod-zz": podYAML("some-catalog-pod-zz"),
	})
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Scraped != 1 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Failed=0", stats)
	}
	if stats.PodTimings != 2 {
		t.Errorf("PodTimings = %d, want 2 tracked pods", stats.PodTimings)
	}

	saved := st.podTimingsSnapshot()
	if len(saved) != 1 {
		t.Fatalf("SavePodTimings calls = %d, want 1", len(saved))
	}
	call := saved[0]
	if call.buildID != buildID || call.variant != "public" || call.clusterName != clusterName {
		t.Errorf("SavePodTimings identity = %+v, want build %s variant public cluster %s", call, buildID, clusterName)
	}
	if call.platform != testJob.Platform {
		t.Errorf("SavePodTimings platform = %q, want %q", call.platform, testJob.Platform)
	}

	got := make(map[string]parser.PodTiming, len(call.pods))
	for _, pod := range call.pods {
		got[pod.PodName] = pod
	}
	if len(got) != 2 {
		t.Fatalf("saved %d pods, want 2: %v", len(got), got)
	}
	if _, ok := got["some-catalog-pod-zz"]; ok {
		t.Errorf("untracked pod was scraped: %v", got)
	}
	apiserver, ok := got["kube-apiserver-abc"]
	if !ok {
		t.Fatalf("tracked kube-apiserver pod missing: %v", got)
	}
	if apiserver.Component != "kube-apiserver" {
		t.Errorf("component = %q, want kube-apiserver", apiserver.Component)
	}
	if apiserver.ScheduledSec == nil || *apiserver.ScheduledSec != 5 {
		t.Errorf("ScheduledSec = %v, want 5", apiserver.ScheduledSec)
	}
	if apiserver.ReadySec == nil || *apiserver.ReadySec != 120 {
		t.Errorf("ReadySec = %v, want 120", apiserver.ReadySec)
	}

	// Pod timings are persisted only after SaveRun created the build's run row.
	if runs, _ := st.snapshot(); len(runs) != 1 {
		t.Errorf("saved %d runs, want 1", len(runs))
	}
}

func TestScrapeJobCollectsTeardownTimings(t *testing.T) {
	const buildID = "build-teardown"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: "public-a9258745dd"},
	)
	src.objectData[destroyGuestsLogPath(gcsPrefixFor(buildID), testJob.Target)] = []byte(strings.Join([]string{
		`{"ts":"2026-12-02T16:00:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-a9258745dd"}`,
		`{"ts":"2026-12-02T16:05:00Z","msg":"Destroying infrastructure","namespace":"clusters","name":"public-a9258745dd"}`,
		`{"ts":"2026-12-02T16:10:00Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-a9258745dd"}`,
	}, "\n"))
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Scraped != 1 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Failed=0", stats)
	}
	if stats.Teardowns != 1 {
		t.Errorf("Teardowns = %d, want 1", stats.Teardowns)
	}

	teardowns := st.teardownsSnapshot()[buildID]
	if len(teardowns) != 1 {
		t.Fatalf("saved %d teardowns, want 1", len(teardowns))
	}
	td := teardowns[0]
	if td.ClusterName != "public-a9258745dd" {
		t.Errorf("teardown ClusterName = %q, want public-a9258745dd", td.ClusterName)
	}
	if td.Platform != testJob.Platform || td.Variant != "public" {
		t.Errorf("teardown platform/variant = %q/%q, want %q/public", td.Platform, td.Variant, testJob.Platform)
	}
	requireFloatPtr(t, "teardown.HCDestroySec", td.HCDestroySec, 300)
	requireFloatPtr(t, "teardown.InfraDestroySec", td.InfraDestroySec, 300)
	requireFloatPtr(t, "teardown.TotalDestroySec", td.TotalDestroySec, 600)
	if !td.Succeeded {
		t.Errorf("teardown Succeeded = false, want true")
	}
}

func TestScrapeJobRescrapeProcessesExistingBuilds(t *testing.T) {
	const buildID = "build-existing"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: "public-a9258745dd"},
	)
	st := newFakeRunStore()
	st.existing[buildID] = true

	sc := New(src, st, testConfig(), testLogger())
	sc.SetRescrape(true)
	stats, err := sc.ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Discovered != 1 || stats.Skipped != 0 || stats.Scraped != 1 || stats.Clusters != 1 {
		t.Errorf("stats = %+v, want Discovered=1 Skipped=0 Scraped=1 Clusters=1", stats)
	}
	if ids := st.hasBuildSnapshot(); len(ids) != 0 {
		t.Errorf("HasBuild calls = %v, want none when rescraping", ids)
	}
	if runs, _ := st.snapshot(); len(runs) != 1 {
		t.Errorf("saved %d runs on rescrape, want 1", len(runs))
	}
}

var testAzureJob = config.JobConfig{
	Name:     "pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed",
	Platform: "azure",
	Target:   "e2e-v2-azure-self-managed",
	JobType:  "presubmit",
	Branch:   "main",
}

// rendezvousSource is a fakeArtifactSource whose first ListPrefixes calls for
// build dump directories block until `want` builds are in flight at once. Every
// build scrape starts with that call, so reaching the rendezvous proves builds
// from multiple jobs are being scraped concurrently.
type rendezvousSource struct {
	*fakeArtifactSource
	want    int
	timeout time.Duration

	mu          sync.Mutex
	arrived     []string
	inFlight    int
	maxInFlight int
	timedOut    bool
	opened      chan struct{}
	once        sync.Once
}

func newRendezvousSource(want int) *rendezvousSource {
	return &rendezvousSource{
		fakeArtifactSource: newFakeArtifactSource(),
		want:               want,
		timeout:            10 * time.Second,
		opened:             make(chan struct{}),
	}
}

func (r *rendezvousSource) ListPrefixes(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasSuffix(prefix, "/dump/artifacts/") {
		r.arrive(ctx, prefix)
	}
	return r.fakeArtifactSource.ListPrefixes(ctx, prefix)
}

func (r *rendezvousSource) arrive(ctx context.Context, prefix string) {
	r.mu.Lock()
	r.arrived = append(r.arrived, prefix)
	r.inFlight++
	if r.inFlight > r.maxInFlight {
		r.maxInFlight = r.inFlight
	}
	if r.inFlight >= r.want {
		r.once.Do(func() { close(r.opened) })
	}
	r.mu.Unlock()

	select {
	case <-r.opened:
	case <-ctx.Done():
		r.mu.Lock()
		r.timedOut = true
		r.mu.Unlock()
	case <-time.After(r.timeout):
		r.mu.Lock()
		r.timedOut = true
		r.mu.Unlock()
	}

	r.mu.Lock()
	r.inFlight--
	r.mu.Unlock()
}

func (r *rendezvousSource) gate() (arrived []string, maxInFlight int, timedOut bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.arrived...), r.maxInFlight, r.timedOut
}

func TestScrapeJobsScrapesJobsConcurrently(t *testing.T) {
	jobs := []config.JobConfig{testJob, testAzureJob}
	buildsPerJob := 2

	src := newRendezvousSource(2)
	for _, job := range jobs {
		for i := 0; i < buildsPerJob; i++ {
			buildID := fmt.Sprintf("%s-build-%d", job.Platform, i)
			src.buildsByJob[job.Name] = append(src.buildsByJob[job.Name], testBuildForJob(job, buildID))
			addBuildArtifacts(src.fakeArtifactSource, gcsPrefixForJob(job, buildID), job.Target,
				variantFixture{dir: "public-114c483186/", name: "public-" + buildID},
			)
		}
	}
	st := newFakeRunStore()
	cfg := testConfig()
	cfg.Concurrency = 2

	stats, err := New(src, st, cfg, testLogger()).ScrapeJobs(context.Background(), jobs)
	if err != nil {
		t.Fatalf("ScrapeJobs returned error: %v", err)
	}

	want := RunStats{Discovered: 4, Scraped: 4, Clusters: 4}
	if stats != want {
		t.Errorf("stats = %+v, want %+v", stats, want)
	}

	runs, _ := st.snapshot()
	if len(runs) != buildsPerJob*len(jobs) {
		t.Fatalf("saved %d runs, want %d", len(runs), buildsPerJob*len(jobs))
	}
	for _, job := range jobs {
		for i := 0; i < buildsPerJob; i++ {
			buildID := fmt.Sprintf("%s-build-%d", job.Platform, i)
			if _, ok := runs[buildID]; !ok {
				t.Errorf("%s build %s was not saved", job.Platform, buildID)
			}
		}
	}

	arrived, maxInFlight, timedOut := src.gate()
	if timedOut {
		t.Fatalf("builds never reached the shared worker pool concurrently: %v", arrived)
	}
	if maxInFlight != 2 {
		t.Errorf("max in-flight builds = %d, want 2 (bounded by concurrency)", maxInFlight)
	}
	if len(arrived) < 2 {
		t.Fatalf("arrived = %v, want at least 2 builds", arrived)
	}
	// Round-robin interleaving means the first builds queued for each job are
	// handed to the pool at the same time, so the first pair spans both jobs.
	first, second := arrived[0], arrived[1]
	awsFirst := strings.Contains(first, testJob.Name) && strings.Contains(second, testAzureJob.Name)
	azureFirst := strings.Contains(first, testAzureJob.Name) && strings.Contains(second, testJob.Name)
	if !awsFirst && !azureFirst {
		t.Errorf("first concurrent builds = %q, %q, want one from each job", first, second)
	}

	calls := src.listBuildCallsSnapshot()
	if len(calls) != len(jobs) {
		t.Errorf("ListRecentBuilds calls = %d, want %d (one per job)", len(calls), len(jobs))
	}
}

func TestScrapeJobsIsolatesListBuildErrors(t *testing.T) {
	jobs := []config.JobConfig{testJob, testAzureJob}
	const azureBuilds = 2

	src := newFakeArtifactSource()
	src.buildsErrByJob[testJob.Name] = errors.New("prow unavailable")
	for i := 0; i < azureBuilds; i++ {
		buildID := fmt.Sprintf("azure-build-%d", i)
		src.buildsByJob[testAzureJob.Name] = append(src.buildsByJob[testAzureJob.Name], testBuildForJob(testAzureJob, buildID))
		addBuildArtifacts(src, gcsPrefixForJob(testAzureJob, buildID), testAzureJob.Target,
			variantFixture{dir: "public-114c483186/", name: "public-" + buildID},
		)
	}
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJobs(context.Background(), jobs)
	if err != nil {
		t.Fatalf("ScrapeJobs returned error, want per-job isolation: %v", err)
	}
	want := RunStats{Discovered: azureBuilds, Scraped: azureBuilds, Clusters: azureBuilds}
	if stats != want {
		t.Errorf("stats = %+v, want %+v", stats, want)
	}

	runs, _ := st.snapshot()
	if len(runs) != azureBuilds {
		t.Fatalf("saved %d runs, want %d", len(runs), azureBuilds)
	}
	for i := 0; i < azureBuilds; i++ {
		buildID := fmt.Sprintf("azure-build-%d", i)
		if _, ok := runs[buildID]; !ok {
			t.Errorf("build %s from the healthy job was not saved", buildID)
		}
	}

	listed := make(map[string]bool)
	for _, call := range src.listBuildCallsSnapshot() {
		listed[call.jobName] = true
	}
	for _, job := range jobs {
		if !listed[job.Name] {
			t.Errorf("ListRecentBuilds was not attempted for %s", job.Name)
		}
	}
}

func TestInterleaveTasksRoundRobin(t *testing.T) {
	pending := func(ids ...string) []gcs.BuildSummary {
		builds := make([]gcs.BuildSummary, 0, len(ids))
		for _, id := range ids {
			builds = append(builds, testBuild(id))
		}
		return builds
	}
	discoveries := []jobDiscovery{
		{job: testJob, pending: pending("aws-1", "aws-2", "aws-3")},
		{job: testAzureJob, pending: pending("azure-1", "azure-2")},
	}

	tasks := interleaveTasks(discoveries)

	wantIDs := []string{"aws-1", "azure-1", "aws-2", "azure-2", "aws-3"}
	wantIdx := []int{0, 1, 0, 1, 0}
	if len(tasks) != len(wantIDs) {
		t.Fatalf("interleaved %d tasks, want %d", len(tasks), len(wantIDs))
	}
	for i, task := range tasks {
		if task.build.ID != wantIDs[i] {
			t.Errorf("task %d build = %s, want %s", i, task.build.ID, wantIDs[i])
		}
		if task.jobIdx != wantIdx[i] {
			t.Errorf("task %d jobIdx = %d, want %d", i, task.jobIdx, wantIdx[i])
		}
	}
}

// podYAMLCreated is podYAML parameterized by creation time and a pre-indented
// block of container statuses, so flap-marking and restart-reason tests can
// describe exactly what the pod dump contained.
func podYAMLCreated(t *testing.T, name, created, containerStatuses string) string {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, created)
	if err != nil {
		t.Fatalf("parse creation time %q: %v", created, err)
	}
	statuses := ""
	if containerStatuses != "" {
		statuses = "  containerStatuses:\n" + containerStatuses
	}
	return fmt.Sprintf(`
metadata:
  name: %s
  namespace: clusters-public-a9258745dd
  creationTimestamp: %q
  labels:
    app: %s
status:
  conditions:
  - type: PodScheduled
    status: "True"
    lastTransitionTime: %q
  - type: Initialized
    status: "True"
    lastTransitionTime: %q
  - type: Ready
    status: "True"
    lastTransitionTime: %q
%s`, name, created, name,
		ts.Add(5*time.Second).Format(time.RFC3339),
		ts.Add(10*time.Second).Format(time.RFC3339),
		ts.Add(2*time.Minute).Format(time.RFC3339),
		statuses)
}

// TestScrapeJobMarksPostRolloutPodsFlapped checks that pods created during the
// initial rollout stay Flapped=false while pods created more than the grace
// period after InitialVersionRollout are flagged before persistence. The
// fixture's version.history completes at 15:37:46Z, so the grace period ends at
// 15:42:46Z.
func TestScrapeJobMarksPostRolloutPodsFlapped(t *testing.T) {
	const buildID = "build-flap"
	const clusterName = "public-a9258745dd"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: clusterName},
	)
	addPodArtifacts(src, gcsPrefixFor(buildID), testJob.Target, "public-114c483186/", clusterName, map[string]string{
		"kube-apiserver-abc": podYAMLCreated(t, "kube-apiserver-abc", "2026-12-02T15:24:30Z", ""),
		"kube-scheduler-xyz": podYAMLCreated(t, "kube-scheduler-xyz", "2026-12-02T15:42:00Z", ""),
		"etcd-0":             podYAMLCreated(t, "etcd-0", "2026-12-02T15:43:00Z", ""),
	})
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.PodTimings != 3 {
		t.Fatalf("PodTimings = %d, want 3", stats.PodTimings)
	}

	saved := st.podTimingsSnapshot()
	if len(saved) != 1 {
		t.Fatalf("SavePodTimings calls = %d, want 1", len(saved))
	}
	got := make(map[string]parser.PodTiming, len(saved[0].pods))
	for _, pod := range saved[0].pods {
		got[pod.PodName] = pod
	}

	for name, wantFlapped := range map[string]bool{
		"kube-apiserver-abc": false, // created before the rollout completed
		"kube-scheduler-xyz": false, // created within the 5m grace period
		"etcd-0":             true,  // created 5m14s after the rollout completed
	} {
		pod, ok := got[name]
		if !ok {
			t.Fatalf("pod %s was not passed to SavePodTimings: %v", name, got)
		}
		if pod.Flapped != wantFlapped {
			t.Errorf("%s Flapped = %v, want %v", name, pod.Flapped, wantFlapped)
		}
	}
}

// TestScrapeJobPersistsRestartReasons checks that OOMKilled and
// CrashLoopBackOff reasons parsed from pod YAML reach SavePodTimings.
func TestScrapeJobPersistsRestartReasons(t *testing.T) {
	const buildID = "build-restarts"
	const clusterName = "public-a9258745dd"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: clusterName},
	)
	addPodArtifacts(src, gcsPrefixFor(buildID), testJob.Target, "public-114c483186/", clusterName, map[string]string{
		"kube-apiserver-abc": podYAMLCreated(t, "kube-apiserver-abc", "2026-12-02T15:30:00Z", `  - restartCount: 2
    lastState:
      terminated:
        reason: OOMKilled
`),
		"etcd-0": podYAMLCreated(t, "etcd-0", "2026-12-02T15:30:00Z", `  - restartCount: 5
    state:
      waiting:
        reason: CrashLoopBackOff
`),
	})
	st := newFakeRunStore()

	if _, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob); err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}

	saved := st.podTimingsSnapshot()
	if len(saved) != 1 {
		t.Fatalf("SavePodTimings calls = %d, want 1", len(saved))
	}
	got := make(map[string]parser.PodTiming, len(saved[0].pods))
	for _, pod := range saved[0].pods {
		got[pod.PodName] = pod
	}

	cases := []struct {
		podName      string
		wantReason   string
		wantRestarts int
	}{
		{"kube-apiserver-abc", "OOMKilled", 2},
		{"etcd-0", "CrashLoopBackOff", 5},
	}
	for _, tc := range cases {
		pod, ok := got[tc.podName]
		if !ok {
			t.Fatalf("pod %s was not passed to SavePodTimings: %v", tc.podName, got)
		}
		if pod.RestartReason != tc.wantReason {
			t.Errorf("%s RestartReason = %q, want %q", tc.podName, pod.RestartReason, tc.wantReason)
		}
		if pod.RestartCount != tc.wantRestarts {
			t.Errorf("%s RestartCount = %d, want %d", tc.podName, pod.RestartCount, tc.wantRestarts)
		}
	}
}

// TestScrapeJobSavesFailedTeardowns ensures a teardown that started but never
// reported completion is persisted with Succeeded=false instead of being
// filtered out.
func TestScrapeJobSavesFailedTeardowns(t *testing.T) {
	const buildID = "build-failed-teardown"
	const clusterName = "public-a9258745dd"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: clusterName},
	)
	src.objectData[destroyGuestsLogPath(gcsPrefixFor(buildID), testJob.Target)] = []byte(strings.Join([]string{
		`{"ts":"2026-12-02T16:00:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-a9258745dd"}`,
		`{"ts":"2026-12-02T16:05:00Z","msg":"Destroying infrastructure","namespace":"clusters","name":"public-a9258745dd"}`,
	}, "\n"))
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Teardowns != 1 {
		t.Errorf("Teardowns = %d, want 1", stats.Teardowns)
	}

	teardowns := st.teardownsSnapshot()[buildID]
	if len(teardowns) != 1 {
		t.Fatalf("saved %d teardowns, want 1", len(teardowns))
	}
	td := teardowns[0]
	if td.ClusterName != clusterName {
		t.Errorf("teardown ClusterName = %q, want %q", td.ClusterName, clusterName)
	}
	if td.Succeeded {
		t.Errorf("teardown Succeeded = true, want false for a destroy that never completed")
	}
	requireFloatPtr(t, "teardown.HCDestroySec", td.HCDestroySec, 300)
	if td.InfraDestroySec != nil || td.TotalDestroySec != nil {
		t.Errorf("teardown infra/total durations = %v/%v, want nil for an incomplete destroy",
			td.InfraDestroySec, td.TotalDestroySec)
	}
}

func TestScrapeJobsRecordsHeartbeatOnQuietCycle(t *testing.T) {
	const buildID = "build-already-scraped"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	st := newFakeRunStore()
	st.existing[buildID] = true // every build skipped -> a quiet cycle

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJobs(context.Background(), []config.JobConfig{testJob})
	if err != nil {
		t.Fatalf("ScrapeJobs returned error: %v", err)
	}
	if stats.Scraped != 0 || stats.Skipped != 1 {
		t.Errorf("stats = %+v, want Scraped=0 Skipped=1", stats)
	}

	beats := st.heartbeatSnapshot()
	if len(beats) != 1 {
		t.Fatalf("recorded %d heartbeats, want 1 for a quiet cycle", len(beats))
	}
	if beats[0].discovered != 1 || beats[0].scraped != 0 || beats[0].failed != 0 {
		t.Errorf("heartbeat = %+v, want discovered=1 scraped=0 failed=0", beats[0])
	}
}

func TestScrapeJobsRecordsHeartbeatWhenScrapingNewBuilds(t *testing.T) {
	const buildID = "build-new"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuild(buildID)}
	addBuildArtifacts(src, gcsPrefixFor(buildID), testJob.Target,
		variantFixture{dir: "public-114c483186/", name: "public-" + buildID},
	)
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJobs(context.Background(), []config.JobConfig{testJob})
	if err != nil {
		t.Fatalf("ScrapeJobs returned error: %v", err)
	}
	if stats.Scraped != 1 {
		t.Errorf("stats = %+v, want Scraped=1", stats)
	}

	beats := st.heartbeatSnapshot()
	if len(beats) != 1 {
		t.Fatalf("recorded %d heartbeats, want 1 after a completed scrape", len(beats))
	}
	if beats[0].discovered != 1 || beats[0].scraped != 1 || beats[0].failed != 0 {
		t.Errorf("heartbeat = %+v, want discovered=1 scraped=1 failed=0", beats[0])
	}
}

func TestScrapeJobsSkipsHeartbeatOnDiscoveryFailure(t *testing.T) {
	src := newFakeArtifactSource()
	src.buildsErrByJob[testJob.Name] = errors.New("prow unavailable")
	st := newFakeRunStore()

	if _, err := New(src, st, testConfig(), testLogger()).ScrapeJobs(context.Background(), []config.JobConfig{testJob}); err != nil {
		t.Fatalf("ScrapeJobs returned error, want per-job isolation: %v", err)
	}

	if beats := st.heartbeatSnapshot(); len(beats) != 0 {
		t.Fatalf("recorded %d heartbeats after a discovery failure, want 0 (must not mask outage)", len(beats))
	}
}

func TestScrapeJobsSkipsHeartbeatWhenHeartbeatWriteFails(t *testing.T) {
	src := newFakeArtifactSource()
	st := newFakeRunStore()
	st.heartbeatErr = errors.New("db down")

	// A heartbeat write failure must not fail the scrape itself.
	if _, err := New(src, st, testConfig(), testLogger()).ScrapeJobs(context.Background(), []config.JobConfig{testJob}); err != nil {
		t.Fatalf("ScrapeJobs returned error on heartbeat write failure: %v", err)
	}
}

var testKubeVirtJob = config.JobConfig{
	Name:     "pull-ci-openshift-hypershift-main-e2e-kubevirt-aws-ovn-reduced",
	Platform: "kubevirt",
	Target:   "e2e-kubevirt-aws-ovn-reduced",
	JobType:  "presubmit",
	Branch:   "main",
	Layout:   config.LayoutV1Dump,
}

// v1DumpBaseFor mirrors the real kubevirt hypershift-dump layout.
func v1DumpBaseFor(prefix, target string) string {
	return fmt.Sprintf("%s/artifacts/%s/hypershift-dump/artifacts/", prefix, target)
}

// addV1DumpArtifacts registers a hypershift-dump build whose HostedCluster and
// NodePools live directly under the dump namespace, matching real kubevirt
// artifacts where the cluster name is an opaque 20-char hash.
func addV1DumpArtifacts(src *fakeArtifactSource, prefix, target string, hcs []string, platform string, npForHC map[string]string) {
	dumpDir := v1DumpBaseFor(prefix, target)
	resPrefix := dumpDir + "namespaces/clusters/hypershift.openshift.io/"
	for _, hc := range hcs {
		hcObj := resPrefix + "hostedclusters/" + hc + ".yaml"
		src.objects[resPrefix] = append(src.objects[resPrefix], hcObj)
		src.objectData[hcObj] = hostedClusterYAMLPlatform(hc, platform)

		npName := npForHC[hc]
		npObj := resPrefix + "nodepools/" + npName + ".yaml"
		src.objects[resPrefix] = append(src.objects[resPrefix], npObj)
		src.objectData[npObj] = nodePoolOwnerYAML(npName, hc)
	}
}

// nodePoolOwnerYAML is a NodePool whose spec.clusterName names its owning
// HostedCluster, so multi-cluster dumps can be attributed correctly.
func nodePoolOwnerYAML(name, clusterName string) []byte {
	return []byte(fmt.Sprintf(`
metadata:
  name: %s
  namespace: clusters
  creationTimestamp: "2026-12-02T15:24:28Z"
spec:
  clusterName: %s
  replicas: 2
status:
  conditions:
  - type: Ready
    status: "True"
    lastTransitionTime: "2026-12-02T15:34:21Z"
`, name, clusterName))
}

func TestScrapeJobKubeVirtV1DumpLayout(t *testing.T) {
	const buildID = "build-kubevirt"
	const clusterName = "936867c5e1a429184fd5"
	const nodepoolName = clusterName + "-np"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuildForJob(testKubeVirtJob, buildID)}
	prefix := gcsPrefixForJob(testKubeVirtJob, buildID)
	addV1DumpArtifacts(src, prefix, testKubeVirtJob.Target, []string{clusterName}, "KubeVirt",
		map[string]string{clusterName: nodepoolName})
	addPodArtifactsIn(src, v1DumpBaseFor(prefix, testKubeVirtJob.Target), clusterName, map[string]string{
		"kube-apiserver-abc": podYAML("kube-apiserver-abc"),
		"etcd-0":             podYAML("etcd-0"),
	})
	// v1-dump builds write teardown under destroy/, not destroy-guests/.
	src.objectData[fmt.Sprintf("%s/artifacts/%s/destroy/build-log.txt", prefix, testKubeVirtJob.Target)] = []byte(strings.Join([]string{
		`{"ts":"2026-12-02T16:00:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"` + clusterName + `"}`,
		`{"ts":"2026-12-02T16:05:00Z","msg":"Destroying infrastructure","namespace":"clusters","name":"` + clusterName + `"}`,
		`{"ts":"2026-12-02T16:10:00Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"` + clusterName + `"}`,
	}, "\n"))
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testKubeVirtJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Scraped != 1 || stats.Failed != 0 || stats.Clusters != 1 {
		t.Errorf("stats = %+v, want Scraped=1 Failed=0 Clusters=1", stats)
	}
	if stats.PodTimings != 2 {
		t.Errorf("PodTimings = %d, want 2", stats.PodTimings)
	}
	if stats.Teardowns != 1 {
		t.Errorf("Teardowns = %d, want 1", stats.Teardowns)
	}
	if calls := src.prefixCallsSnapshot(); len(calls) != 0 {
		// v1-dump builds must not be discovered through the v2 dump/ prefix.
		t.Errorf("ListPrefixes calls = %v, want none for a v1-dump job", calls)
	}

	runs, clustersByBuild := st.snapshot()
	rec, ok := runs[buildID]
	if !ok {
		t.Fatalf("no run saved for build %s", buildID)
	}
	if rec.Platform != "kubevirt" || rec.ClusterCount != 1 {
		t.Errorf("run platform/count = %q/%d, want kubevirt/1", rec.Platform, rec.ClusterCount)
	}

	clusters := clustersByBuild[buildID]
	if len(clusters) != 1 {
		t.Fatalf("saved %d clusters, want 1", len(clusters))
	}
	ct := clusters[0]
	if ct.Variant != "default" {
		t.Errorf("cluster Variant = %q, want default", ct.Variant)
	}
	if ct.ClusterName != clusterName {
		t.Errorf("cluster ClusterName = %q, want %q", ct.ClusterName, clusterName)
	}
	if ct.Platform != "kubevirt" {
		t.Errorf("cluster Platform = %q, want kubevirt", ct.Platform)
	}
	requireFloatPtr(t, "cluster.NodePoolReadySec", ct.NodePoolReadySec, 593)

	savedPods := st.podTimingsSnapshot()
	if len(savedPods) != 1 {
		t.Fatalf("SavePodTimings calls = %d, want 1", len(savedPods))
	}
	if savedPods[0].variant != "default" || savedPods[0].clusterName != clusterName {
		t.Errorf("pod timings identity = variant %q cluster %q, want default/%s",
			savedPods[0].variant, savedPods[0].clusterName, clusterName)
	}
	if savedPods[0].platform != "kubevirt" {
		t.Errorf("pod timings platform = %q, want kubevirt", savedPods[0].platform)
	}

	teardowns := st.teardownsSnapshot()[buildID]
	if len(teardowns) != 1 {
		t.Fatalf("saved %d teardowns, want 1", len(teardowns))
	}
	if teardowns[0].Variant != "default" {
		t.Errorf("teardown Variant = %q, want default", teardowns[0].Variant)
	}
	if teardowns[0].ClusterName != clusterName || teardowns[0].Platform != "kubevirt" {
		t.Errorf("teardown identity = %q/%q, want %s/kubevirt", teardowns[0].ClusterName, teardowns[0].Platform, clusterName)
	}
	requireFloatPtr(t, "teardown.TotalDestroySec", teardowns[0].TotalDestroySec, 600)
}

func TestScrapeJobV1DumpMatchesNodePoolsToClusters(t *testing.T) {
	const buildID = "build-kubevirt-multi"
	first, second := "936867c5e1a429184fd5", "0123456789abcdef0123"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuildForJob(testKubeVirtJob, buildID)}
	prefix := gcsPrefixForJob(testKubeVirtJob, buildID)
	addV1DumpArtifacts(src, prefix, testKubeVirtJob.Target, []string{first, second}, "KubeVirt", map[string]string{
		first:  first + "-np",
		second: second + "-np",
	})
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testKubeVirtJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Clusters != 2 {
		t.Fatalf("Clusters = %d, want 2", stats.Clusters)
	}
	for _, ct := range st.snapshotClusters()[buildID] {
		if ct.Variant != "default" {
			t.Errorf("cluster %s Variant = %q, want default", ct.ClusterName, ct.Variant)
		}
		if ct.NodePoolReadySec == nil {
			t.Errorf("cluster %s has no NodePoolReadySec; its NodePool was not matched", ct.ClusterName)
		}
	}
}

func TestScrapeJobV1DumpMissingDumpDirectory(t *testing.T) {
	const buildID = "build-kubevirt-no-dump"

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuildForJob(testKubeVirtJob, buildID)}
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), testKubeVirtJob)
	if err != nil {
		t.Fatalf("ScrapeJob returned error for a missing v1 dump: %v", err)
	}
	if stats.Scraped != 1 || stats.Clusters != 0 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Clusters=0 Failed=0", stats)
	}
}

func TestScrapeJobGCPV2LayoutDefaultsFromEmptyLayout(t *testing.T) {
	const buildID = "build-gke"

	job := config.JobConfig{
		Name:     "pull-ci-openshift-hypershift-main-e2e-v2-gke",
		Platform: "gcp",
		Target:   "e2e-v2-gke",
		JobType:  "presubmit",
		Branch:   "main",
		// Layout intentionally empty: it must default to v2.
	}

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuildForJob(job, buildID)}
	base := dumpBaseFor(gcsPrefixForJob(job, buildID), job.Target)
	src.prefixes[base] = []string{base + "public-114c483186/"}
	resPrefix := base + "public-114c483186/namespaces/clusters/hypershift.openshift.io/"
	hcObj := resPrefix + "clusters/hostedclusters/hypershift.openshift.io/public-a9258745dd.yaml"
	npObj := resPrefix + "clusters/nodepools/hypershift.openshift.io/public-a9258745dd.yaml"
	src.objects[resPrefix] = []string{hcObj, npObj}
	src.objectData[hcObj] = hostedClusterYAMLPlatform("public-a9258745dd", "GCP")
	src.objectData[npObj] = nodePoolYAML("public-a9258745dd")
	addPodArtifactsIn(src, base+"public-114c483186/", "public-a9258745dd", map[string]string{
		"kube-apiserver-abc": podYAML("kube-apiserver-abc"),
	})
	// v2 builds read teardown from destroy-guests/.
	src.objectData[destroyGuestsLogPath(gcsPrefixForJob(job, buildID), job.Target)] = []byte(strings.Join([]string{
		`{"ts":"2026-12-02T16:00:00Z","msg":"Deleting hosted cluster","namespace":"clusters","name":"public-a9258745dd"}`,
		`{"ts":"2026-12-02T16:10:00Z","msg":"Successfully destroyed cluster and infrastructure","namespace":"clusters","name":"public-a9258745dd"}`,
	}, "\n"))
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), job)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Scraped != 1 || stats.Clusters != 1 || stats.PodTimings != 1 || stats.Teardowns != 1 {
		t.Errorf("stats = %+v, want Scraped=1 Clusters=1 PodTimings=1 Teardowns=1", stats)
	}

	clusters := st.snapshotClusters()[buildID]
	if len(clusters) != 1 {
		t.Fatalf("saved %d clusters, want 1", len(clusters))
	}
	if clusters[0].Variant != "public" || clusters[0].Platform != "gcp" {
		t.Errorf("cluster variant/platform = %q/%q, want public/gcp", clusters[0].Variant, clusters[0].Platform)
	}
	if pods := st.podTimingsSnapshot(); len(pods) != 1 || pods[0].variant != "public" {
		t.Errorf("pod timings = %+v, want one set under variant public", pods)
	}
	if td := st.teardownsSnapshot()[buildID]; len(td) != 1 || td[0].Variant != "public" {
		t.Errorf("teardowns = %+v, want one under variant public", td)
	}
}

var testV1E2EJob = config.JobConfig{
	Name:     "periodic-ci-openshift-hypershift-release-4.21-periodics-e2e-aks",
	Platform: "azure",
	Target:   "e2e-aks",
	JobType:  "periodic",
	Branch:   "release-4.21",
	Layout:   config.LayoutV1E2E,
	E2EStep:  "hypershift-azure-run-e2e",
}

// v1E2EVariantFixture describes one test variant directory in a legacy e2e
// build.
type v1E2EVariantFixture struct {
	dir         string // e.g. "TestCreateCluster"
	namespace   string // HostedCluster namespace, e.g. "e2e-clusters-d6drn"
	clusterName string // e.g. "create-cluster-xvw9t"
}

// addV1E2EBuildArtifacts registers a legacy e2e build's per-variant dumps. Each
// variant holds its HostedCluster/NodePool in an e2e-clusters-<id> namespace and
// its control-plane pods in the matching e2e-clusters-<id>-<cluster> namespace.
// A sibling azure-diagnostics namespace carries cluster-shaped YAMLs that must
// never be scraped as a test variant's dump.
func addV1E2EBuildArtifacts(src *fakeArtifactSource, prefix string, job config.JobConfig, variants []v1E2EVariantFixture, pods map[string]string) {
	base := fmt.Sprintf("%s/artifacts/%s/%s/artifacts/", prefix, job.Target, job.E2EStep)
	for _, v := range variants {
		variantPrefix := base + v.dir + "/"
		src.prefixes[base] = append(src.prefixes[base], variantPrefix)

		nsBase := variantPrefix + "namespaces/"
		src.prefixes[nsBase] = append(src.prefixes[nsBase],
			nsBase+v.namespace+"/",
			nsBase+v.namespace+"-"+v.clusterName+"/",
			nsBase+"azure-diagnostics-123/",
		)

		resPrefix := nsBase + v.namespace + "/hypershift.openshift.io/"
		hcObj := resPrefix + "clusters/hostedclusters/hypershift.openshift.io/" + v.clusterName + ".yaml"
		npObj := resPrefix + "clusters/nodepools/hypershift.openshift.io/" + v.clusterName + ".yaml"
		src.objects[resPrefix] = append(src.objects[resPrefix], hcObj, npObj)
		src.objectData[hcObj] = hostedClusterYAMLPlatform(v.clusterName, "Azure")
		src.objectData[npObj] = nodePoolYAML(v.clusterName)

		diagPrefix := nsBase + "azure-diagnostics-123/hypershift.openshift.io/"
		diagObj := diagPrefix + "clusters/hostedclusters/hypershift.openshift.io/diagnostics-only.yaml"
		src.objects[diagPrefix] = append(src.objects[diagPrefix], diagObj)
		src.objectData[diagObj] = hostedClusterYAMLPlatform("diagnostics-only", "Azure")

		addPodArtifactsInNamespace(src, variantPrefix, v.namespace+"-"+v.clusterName, pods)
	}
}

func TestScrapeJobV1E2ELayout(t *testing.T) {
	const buildID = "build-v1e2e-aks"
	job := testV1E2EJob
	variants := []v1E2EVariantFixture{
		{dir: "TestCreateCluster", namespace: "e2e-clusters-d6drn", clusterName: "create-cluster-xvw9t"},
		{dir: "TestAutoscaling", namespace: "e2e-clusters-k2m4p", clusterName: "autoscaling-zk8pq"},
	}

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuildForJob(job, buildID)}
	prefix := gcsPrefixForJob(job, buildID)
	addV1E2EBuildArtifacts(src, prefix, job, variants, map[string]string{
		"kube-apiserver-abc": podYAML("kube-apiserver-abc"),
		"etcd-0":             podYAML("etcd-0"),
	})

	base := fmt.Sprintf("%s/artifacts/%s/%s/artifacts/", prefix, job.Target, job.E2EStep)
	src.objectData[base+"TestCreateCluster/destroy.log"] = []byte(strings.Join([]string{
		`{"ts":1796735879.3050342,"msg":"Found hosted cluster","namespace":"e2e-clusters-d6drn","name":"create-cluster-xvw9t"}`,
		`{"ts":1796736109.4446247,"msg":"Deleted role assignment","scope":"/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/create-cluster-xvw9t-create-cluster-xvw9t/providers/Microsoft.Authorization/roleAssignments/abc"}`,
		`{"ts":1796736419.7430193,"msg":"Successfully destroyed cluster and infrastructure","namespace":"e2e-clusters-d6drn","name":"create-cluster-xvw9t","infraID":"create-cluster-xvw9t"}`,
	}, "\n"))
	src.objectData[base+"TestAutoscaling/destroy.log"] = []byte(strings.Join([]string{
		`{"ts":1796737000.5,"msg":"Found hosted cluster","namespace":"e2e-clusters-k2m4p","name":"autoscaling-zk8pq"}`,
		`{"ts":1796737300.5,"msg":"Successfully destroyed cluster and infrastructure","namespace":"e2e-clusters-k2m4p","name":"autoscaling-zk8pq","infraID":"autoscaling-zk8pq"}`,
	}, "\n"))
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), job)
	if err != nil {
		t.Fatalf("ScrapeJob returned error: %v", err)
	}
	if stats.Scraped != 1 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Failed=0", stats)
	}
	if stats.Clusters != 2 || stats.PodTimings != 4 || stats.Teardowns != 2 {
		t.Errorf("stats = %+v, want Clusters=2 PodTimings=4 Teardowns=2", stats)
	}

	runs, clustersByBuild := st.snapshot()
	rec, ok := runs[buildID]
	if !ok {
		t.Fatalf("no run saved for build %s", buildID)
	}
	if rec.Platform != "azure" || rec.ClusterCount != 2 {
		t.Errorf("run platform/count = %q/%d, want azure/2", rec.Platform, rec.ClusterCount)
	}

	clustersByVariant := make(map[string]parser.ClusterTiming, len(clustersByBuild[buildID]))
	for _, ct := range clustersByBuild[buildID] {
		clustersByVariant[ct.Variant] = ct
	}
	for _, v := range variants {
		ct, ok := clustersByVariant[v.dir]
		if !ok {
			t.Errorf("missing cluster for variant %q; got variants %v", v.dir, clustersByVariant)
			continue
		}
		if ct.ClusterName != v.clusterName {
			t.Errorf("variant %q cluster = %q, want %q", v.dir, ct.ClusterName, v.clusterName)
		}
	}

	podsByVariant := make(map[string]savedPodTimings, len(variants))
	for _, pt := range st.podTimingsSnapshot() {
		podsByVariant[pt.variant] = pt
	}
	for _, v := range variants {
		pt, ok := podsByVariant[v.dir]
		if !ok {
			t.Errorf("missing pod timings for variant %q; got %+v", v.dir, podsByVariant)
			continue
		}
		if pt.clusterName != v.clusterName || len(pt.pods) != 2 {
			t.Errorf("variant %q pod timings = cluster %q with %d pods, want %q with 2",
				v.dir, pt.clusterName, len(pt.pods), v.clusterName)
		}
	}

	teardownsByVariant := make(map[string]parser.TeardownTiming, len(variants))
	for _, td := range st.teardownsSnapshot()[buildID] {
		teardownsByVariant[td.Variant] = td
	}
	for _, v := range variants {
		td, ok := teardownsByVariant[v.dir]
		if !ok {
			t.Errorf("missing teardown for variant %q; got %+v", v.dir, teardownsByVariant)
			continue
		}
		if td.ClusterName != v.clusterName || !td.Succeeded {
			t.Errorf("variant %q teardown = cluster %q succeeded %v, want %q succeeded", v.dir, td.ClusterName, td.Succeeded, v.clusterName)
		}
		if td.StartedAt.IsZero() || td.TotalDestroySec == nil {
			t.Errorf("variant %q teardown missing timing data: %+v", v.dir, td)
		}
	}
}

func TestScrapeJobV1E2EMissingE2EStep(t *testing.T) {
	const buildID = "build-v1e2e-no-step"
	job := testV1E2EJob
	job.E2EStep = ""

	src := newFakeArtifactSource()
	src.builds = []gcs.BuildSummary{testBuildForJob(job, buildID)}
	st := newFakeRunStore()

	stats, err := New(src, st, testConfig(), testLogger()).ScrapeJob(context.Background(), job)
	if err != nil {
		t.Fatalf("ScrapeJob returned error without an e2e step: %v", err)
	}
	if stats.Scraped != 1 || stats.Clusters != 0 || stats.Failed != 0 {
		t.Errorf("stats = %+v, want Scraped=1 Clusters=0 Failed=0", stats)
	}
	if calls := src.prefixCallsSnapshot(); len(calls) != 0 {
		t.Errorf("ListPrefixes calls = %v, want none without an e2e step", calls)
	}
}
