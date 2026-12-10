package scraper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/hypershift-community/lifecycle-perf/internal/config"
	"github.com/hypershift-community/lifecycle-perf/internal/gcs"
	"github.com/hypershift-community/lifecycle-perf/internal/parser"
	"github.com/hypershift-community/lifecycle-perf/internal/promdump"
	"github.com/hypershift-community/lifecycle-perf/internal/store"
)

// ArtifactSource is the narrow view of the GCS client that the scraper needs.
// It exists so build discovery and artifact parsing can be unit tested without
// network access. *gcs.Client satisfies it.
type ArtifactSource interface {
	ListRecentBuilds(ctx context.Context, jobName, jobType string, maxPages, maxBuilds int) ([]gcs.BuildSummary, error)
	ListPrefixes(ctx context.Context, prefix string) ([]string, error)
	ListObjects(ctx context.Context, prefix string) ([]string, error)
	FetchObject(ctx context.Context, objectPath string) ([]byte, error)
}

// RunStore is the narrow persistence view the scraper needs. store.Store
// satisfies it; tests only have to implement these methods.
type RunStore interface {
	HasBuild(ctx context.Context, buildID string) (bool, error)
	SaveRun(ctx context.Context, run store.RunRecord, clusters []parser.ClusterTiming) error
	SavePromObservations(ctx context.Context, buildID string, obs []promdump.Observation) error
	SavePodTimings(ctx context.Context, buildID, platform, variant, clusterName string, pods []parser.PodTiming) error
	SaveTeardownTimings(ctx context.Context, buildID string, teardowns []parser.TeardownTiming) error
}

var (
	_ ArtifactSource = (*gcs.Client)(nil)
	_ RunStore       = (store.Store)(nil)
)

type Scraper struct {
	source      ArtifactSource
	store       RunStore
	prowBaseURL string
	concurrency int
	maxPages    int
	maxBuilds   int
	skipPending bool
	rescrape    bool
	logger      *slog.Logger
}

type RunStats struct {
	Discovered int
	Skipped    int
	Scraped    int
	Clusters   int
	PodTimings int
	Teardowns  int
	Failed     int
}

func New(source ArtifactSource, st RunStore, cfg config.Config, logger *slog.Logger) *Scraper {
	conc := cfg.Concurrency
	if conc <= 0 {
		conc = 4
	}
	return &Scraper{
		source:      source,
		store:       st,
		prowBaseURL: cfg.ProwBaseURL,
		concurrency: conc,
		maxPages:    cfg.MaxPages,
		maxBuilds:   cfg.MaxBuilds,
		skipPending: cfg.SkipPending,
		logger:      logger,
	}
}

// SetRescrape controls whether already-scraped builds are revisited. When true,
// ScrapeJob re-processes builds even if HasBuild reports them present, so
// pod_timings and teardown_timings can be backfilled idempotently.
func (s *Scraper) SetRescrape(rescrape bool) {
	s.rescrape = rescrape
}

// ScrapeJobs scrapes every configured job. Builds are discovered for all jobs
// concurrently, then the pending builds are interleaved round-robin and drained
// through one shared worker pool bounded by s.concurrency. Interleaving means
// builds from every job start landing immediately instead of one job's backlog
// finishing before the next job begins. A job whose build listing fails is
// logged and skipped; the remaining jobs are still scraped.
func (s *Scraper) ScrapeJobs(ctx context.Context, jobs []config.JobConfig) (RunStats, error) {
	discoveries := s.discoverJobs(ctx, jobs)
	perJob := s.scrapeBuilds(ctx, interleaveTasks(discoveries))

	var total RunStats
	discoveryOK := true
	for i, d := range discoveries {
		if d.err != nil {
			discoveryOK = false
		}
		stats := addStats(d.stats, perJob[i])
		total = addStats(total, stats)
		if len(d.pending) > 0 {
			s.logJobComplete(d.job, stats)
		}
	}
	s.recordHeartbeat(ctx, jobs, total, discoveryOK)
	return total, nil
}

// recordHeartbeat records a clean scrape cycle so freshness queries advance even
// when no new builds were found. It deliberately skips the write when there are
// no jobs, when any job's discovery failed, or when the context was canceled:
// those are real outages and must still trip the stale-data banner.
func (s *Scraper) recordHeartbeat(ctx context.Context, jobs []config.JobConfig, total RunStats, discoveryOK bool) {
	if len(jobs) == 0 || !discoveryOK || ctx.Err() != nil {
		return
	}
	rec, ok := s.store.(store.ScrapeHeartbeatRecorder)
	if !ok {
		return
	}
	if err := rec.RecordScrapeHeartbeat(ctx, time.Now().UTC(), total.Discovered, total.Scraped, total.Failed); err != nil {
		s.logger.Warn("record scraper heartbeat failed", "err", err)
	}
}

// ScrapeJob scrapes a single job through the same discovery and build-worker
// path ScrapeJobs uses.
func (s *Scraper) ScrapeJob(ctx context.Context, job config.JobConfig) (RunStats, error) {
	d, err := s.discoverJob(ctx, job)
	if err != nil {
		return d.stats, err
	}
	if len(d.pending) == 0 {
		return d.stats, nil
	}

	stats := addStats(d.stats, s.scrapeBuilds(ctx, interleaveTasks([]jobDiscovery{d}))[0])
	s.logJobComplete(job, stats)
	return stats, nil
}

// jobDiscovery is the outcome of listing and filtering one job's recent builds.
type jobDiscovery struct {
	job     config.JobConfig
	pending []gcs.BuildSummary
	stats   RunStats // Discovered and Skipped are populated during discovery.
	err     error    // Non-nil when ListRecentBuilds failed for this job.
}

// discoverJobs runs discoverJob for every job concurrently and returns the
// results in the input job order. A failed listing is logged and yields a
// discovery carrying only the error, so one broken job never blocks the rest.
func (s *Scraper) discoverJobs(ctx context.Context, jobs []config.JobConfig) []jobDiscovery {
	discoveries := make([]jobDiscovery, len(jobs))
	var wg sync.WaitGroup
	for i := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := s.discoverJob(ctx, jobs[i])
			if err != nil {
				s.logger.Error("job scrape failed", "job", jobs[i].Name, "err", err)
			}
			discoveries[i] = d
		}()
	}
	wg.Wait()
	return discoveries
}

// discoverJob lists a job's recent builds and filters out those that need no
// work: pending results, builds without a GCS prefix, and already-scraped
// builds. The returned stats always carry the Discovered and Skipped counts.
func (s *Scraper) discoverJob(ctx context.Context, job config.JobConfig) (jobDiscovery, error) {
	d := jobDiscovery{job: job}

	builds, err := s.source.ListRecentBuilds(ctx, job.Name, job.JobType, s.maxPages, s.maxBuilds)
	if err != nil {
		d.err = err
		return d, fmt.Errorf("list builds for %s: %w", job.Name, err)
	}
	d.stats.Discovered = len(builds)
	s.logger.Info("discovered builds", "job", job.Name, "count", len(builds))

	for _, b := range builds {
		if s.skipPending && strings.EqualFold(b.Result, "PENDING") {
			d.stats.Skipped++
			continue
		}
		if b.GCSPrefix() == "" {
			d.stats.Skipped++
			continue
		}
		if !s.rescrape {
			exists, err := s.store.HasBuild(ctx, b.ID)
			if err != nil {
				s.logger.Warn("check build existence failed", "build_id", b.ID, "err", err)
				continue
			}
			if exists {
				d.stats.Skipped++
				continue
			}
		}
		d.pending = append(d.pending, b)
	}

	if len(d.pending) == 0 {
		s.logger.Info("no new builds to scrape", "job", job.Name, "skipped", d.stats.Skipped)
		return d, nil
	}
	s.logger.Info("scraping new builds", "job", job.Name, "count", len(d.pending), "concurrency", s.concurrency)
	return d, nil
}

// buildTask pairs a pending build with the job that owns it. jobIdx indexes the
// owning job in the caller's discovery slice so per-job stats stay separate even
// if two configured jobs share a name.
type buildTask struct {
	job    config.JobConfig
	build  gcs.BuildSummary
	jobIdx int
}

// interleaveTasks flattens every job's pending builds into a single task list,
// taking one build per job per round so a shared worker pool starts on builds
// from all jobs at once.
func interleaveTasks(discoveries []jobDiscovery) []buildTask {
	var tasks []buildTask
	for round := 0; ; round++ {
		queued := false
		for i, d := range discoveries {
			if round >= len(d.pending) {
				continue
			}
			tasks = append(tasks, buildTask{job: d.job, build: d.pending[round], jobIdx: i})
			queued = true
		}
		if !queued {
			return tasks
		}
	}
}

// scrapeBuilds drains tasks through a single worker pool of at most
// s.concurrency workers and returns per-job scrape stats keyed by jobIdx. Each
// build failure is isolated: it is logged and counted against its own job.
func (s *Scraper) scrapeBuilds(ctx context.Context, tasks []buildTask) map[int]RunStats {
	perJob := make(map[int]RunStats)
	if len(tasks) == 0 {
		return perJob
	}

	workers := s.concurrency
	if workers > len(tasks) {
		workers = len(tasks)
	}

	ch := make(chan buildTask, len(tasks))
	for _, t := range tasks {
		ch <- t
	}
	close(ch)

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range ch {
				if ctx.Err() != nil {
					return
				}
				res, err := s.scrapeBuild(ctx, t.job, t.build)
				if err != nil {
					s.logger.Warn("scrape build failed", "job", t.job.Name, "build_id", t.build.ID, "err", err)
				}

				mu.Lock()
				st := perJob[t.jobIdx]
				if err != nil {
					st.Failed++
				} else {
					st.Scraped++
					st.Clusters += res.clusters
					st.PodTimings += res.podTimings
					st.Teardowns += res.teardowns
				}
				perJob[t.jobIdx] = st
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	return perJob
}

// logJobComplete records a job's final scrape counters.
func (s *Scraper) logJobComplete(job config.JobConfig, stats RunStats) {
	s.logger.Info("completed job scrape",
		"job", job.Name,
		"discovered", stats.Discovered,
		"skipped", stats.Skipped,
		"scraped", stats.Scraped,
		"clusters", stats.Clusters,
		"pod_timings", stats.PodTimings,
		"teardowns", stats.Teardowns,
		"failed", stats.Failed,
	)
}

// addStats returns the field-wise sum of two RunStats.
func addStats(a, b RunStats) RunStats {
	return RunStats{
		Discovered: a.Discovered + b.Discovered,
		Skipped:    a.Skipped + b.Skipped,
		Scraped:    a.Scraped + b.Scraped,
		Clusters:   a.Clusters + b.Clusters,
		PodTimings: a.PodTimings + b.PodTimings,
		Teardowns:  a.Teardowns + b.Teardowns,
		Failed:     a.Failed + b.Failed,
	}
}

// buildResult reports what a single build scrape produced.
type buildResult struct {
	clusters   int
	podTimings int
	teardowns  int
}

// clusterPods pairs a cluster's identity with the pod timings collected for it,
// so they can be persisted once the run's foreign-key row exists.
type clusterPods struct {
	variant     string
	clusterName string
	pods        []parser.PodTiming
}

// defaultV1Variant is the single variant label used for v1-dump builds. Their
// only cluster is named with an opaque 20-char hash, so using that name as the
// variant would scatter unrelated builds across cosmetic variants.
const defaultV1Variant = "default"

// defaultClusterNamespace is the HostedCluster namespace used by v2 and
// v1-dump builds; v1 e2e builds put clusters in a per-run e2e-clusters-<id>
// namespace instead.
const defaultClusterNamespace = "clusters"

// variantScrape identifies one v1 e2e test variant directory and the variant
// label its clusters and teardowns share.
type variantScrape struct {
	prefix  string
	variant string
}

func (s *Scraper) scrapeBuild(ctx context.Context, job config.JobConfig, b gcs.BuildSummary) (buildResult, error) {
	prefix := b.GCSPrefix()

	var clusters []parser.ClusterTiming
	var podSets []clusterPods
	var e2eVariants []variantScrape
	switch job.EffectiveLayout() {
	case config.LayoutV1Dump:
		cs, ps := s.scrapeDumpDir(ctx, v1DumpDir(prefix, job.Target), defaultClusterNamespace, defaultV1Variant)
		clusters = append(clusters, cs...)
		podSets = append(podSets, ps...)
	case config.LayoutV1E2E:
		// Without the ci-operator step directory there is no artifact tree to
		// scan; a misconfigured job must not fail the whole scrape cycle.
		if job.E2EStep == "" {
			return buildResult{}, nil
		}
		cs, ps, variants, err := s.scrapeV1E2EBuild(ctx, job, prefix)
		if err != nil {
			return buildResult{}, err
		}
		clusters = append(clusters, cs...)
		podSets = append(podSets, ps...)
		e2eVariants = append(e2eVariants, variants...)
	default:
		dumpBase := fmt.Sprintf("%s/artifacts/%s/dump/artifacts/", prefix, job.Target)
		variantPrefixes, err := s.source.ListPrefixes(ctx, dumpBase)
		if err != nil && !errors.Is(err, gcs.ErrNotFound) {
			return buildResult{}, fmt.Errorf("list dump variants (%s): %w", dumpBase, err)
		}
		for _, vp := range variantPrefixes {
			variant := parser.NormalizeVariant(vp)
			if variant == "" {
				continue
			}
			cs, ps := s.scrapeDumpDir(ctx, vp, defaultClusterNamespace, variant)
			clusters = append(clusters, cs...)
			podSets = append(podSets, ps...)
		}
	}

	rec := store.RunRecord{
		BuildID:         b.ID,
		JobName:         job.Name,
		JobType:         job.JobType,
		Platform:        job.Platform,
		Branch:          job.Branch,
		Result:          b.Result,
		StartedAt:       b.Started,
		DurationSeconds: float64(b.Duration) / float64(time.Second),
		SpyglassURL:     s.prowBaseURL + b.SpyglassLink,
		GCSPrefix:       prefix,
		ClusterCount:    len(clusters),
	}
	if b.Refs != nil {
		rec.BaseSHA = b.Refs.BaseSHA
		if len(b.Refs.Pulls) > 0 {
			pr := b.Refs.Pulls[0]
			n := pr.Number
			rec.PRNumber = &n
			rec.PRAuthor = pr.Author
			rec.PRTitle = pr.Title
			rec.HeadSHA = pr.SHA
		}
	}

	if err := s.store.SaveRun(ctx, rec, clusters); err != nil {
		return buildResult{}, fmt.Errorf("save run %s: %w", b.ID, err)
	}

	res := buildResult{clusters: len(clusters)}
	res.podTimings = s.savePodTimings(ctx, job.Platform, b.ID, podSets)
	if job.EffectiveLayout() == config.LayoutV1E2E {
		res.teardowns = s.saveV1E2ETeardowns(ctx, job, b.ID, e2eVariants)
	} else {
		res.teardowns = s.saveTeardownTimings(ctx, job, b.ID, prefix)
	}

	s.savePromObservations(ctx, b.ID, promMetricsObjectPaths(prefix, job.Target))

	return res, nil
}

// scrapeV1E2EBuild scrapes every test variant of a legacy e2e build. Each
// variant directory holds per-namespace dumps, and the variant dirs are also
// returned so their destroy.log files can be parsed for teardowns.
func (s *Scraper) scrapeV1E2EBuild(ctx context.Context, job config.JobConfig, prefix string) ([]parser.ClusterTiming, []clusterPods, []variantScrape, error) {
	base := fmt.Sprintf("%s/artifacts/%s/%s/artifacts/", prefix, job.Target, job.E2EStep)
	variantPrefixes, err := s.source.ListPrefixes(ctx, base)
	if err != nil && !errors.Is(err, gcs.ErrNotFound) {
		return nil, nil, nil, fmt.Errorf("list e2e variants (%s): %w", base, err)
	}

	var clusters []parser.ClusterTiming
	var podSets []clusterPods
	var variants []variantScrape
	for _, vp := range variantPrefixes {
		variant := parser.NormalizeVariant(vp)
		if variant == "" {
			continue
		}
		variants = append(variants, variantScrape{prefix: vp, variant: variant})
		for _, hcNS := range s.v1E2EClusterNamespaces(ctx, vp) {
			cs, ps := s.scrapeDumpDir(ctx, vp, hcNS, variant)
			clusters = append(clusters, cs...)
			podSets = append(podSets, ps...)
		}
	}
	return clusters, podSets, variants, nil
}

// v1E2EClusterNamespaces returns the HostedCluster namespaces inside one v1
// e2e variant directory. The same tree also holds per-cluster control-plane
// namespaces and diagnostics namespaces, which must not be scraped as dumps.
func (s *Scraper) v1E2EClusterNamespaces(ctx context.Context, variantPrefix string) []string {
	prefix := variantPrefix + "namespaces/"
	nsPrefixes, err := s.source.ListPrefixes(ctx, prefix)
	if err != nil {
		if !errors.Is(err, gcs.ErrNotFound) {
			s.logger.Debug("list e2e namespaces failed", "prefix", prefix, "err", err)
		}
		return nil
	}

	var namespaces []string
	for _, nsPrefix := range nsPrefixes {
		ns := strings.Trim(strings.TrimPrefix(nsPrefix, prefix), "/")
		if isV1E2EClusterNamespace(ns) {
			namespaces = append(namespaces, ns)
		}
	}
	return namespaces
}

// isV1E2EClusterNamespace reports whether ns is a v1 e2e HostedCluster
// namespace. Real builds use e2e-clusters-<id>; per-cluster namespaces carry a
// further "-<cluster>" segment and diagnostics dumps use other prefixes.
func isV1E2EClusterNamespace(ns string) bool {
	if ns == defaultClusterNamespace {
		return true
	}
	return strings.HasPrefix(ns, "e2e-clusters-") &&
		!strings.Contains(strings.TrimPrefix(ns, "e2e-clusters-"), "-")
}

// v1DumpDir returns the hypershift-dump directory a v1-dump job writes its
// single cluster dump under.
func v1DumpDir(prefix, target string) string {
	return fmt.Sprintf("%s/artifacts/%s/hypershift-dump/artifacts/", prefix, target)
}

// nodePoolOwner is the subset of a NodePool needed to attribute it to its
// HostedCluster when a dump directory holds more than one cluster.
type nodePoolOwner struct {
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		ClusterName string `yaml:"clusterName"`
	} `yaml:"spec"`
}

// nodePoolBelongsTo reports whether the NodePool at objPath belongs to the
// named HostedCluster. It prefers spec.clusterName and falls back to the
// resource-name prefix convention (<cluster>-<suffix>).
func nodePoolBelongsTo(raw []byte, objPath, clusterName string) bool {
	var owner nodePoolOwner
	if err := yaml.Unmarshal(raw, &owner); err != nil {
		return false
	}
	if owner.Spec.ClusterName != "" {
		return owner.Spec.ClusterName == clusterName
	}
	name := owner.Metadata.Name
	if name == "" {
		name = strings.TrimSuffix(path.Base(objPath), ".yaml")
	}
	return name == clusterName || strings.HasPrefix(name, clusterName+"-")
}

// scrapeDumpDir parses every HostedCluster found in the hcNamespace under
// dumpDir's namespaces/<hcNamespace>/hypershift.openshift.io tree, attaches the
// NodePools that belong to each, and scrapes the matching control-plane pods. A
// missing or unreadable directory yields no clusters: not every job carries a
// dump, which must not fail the build scrape.
func (s *Scraper) scrapeDumpDir(ctx context.Context, dumpDir, hcNamespace, variant string) ([]parser.ClusterTiming, []clusterPods) {
	if hcNamespace == "" {
		hcNamespace = defaultClusterNamespace
	}
	resPrefix := dumpDir + "namespaces/" + hcNamespace + "/hypershift.openshift.io/"
	objects, err := s.source.ListObjects(ctx, resPrefix)
	if errors.Is(err, gcs.ErrNotFound) {
		s.logger.Debug("no cluster dump directory", "prefix", resPrefix)
		return nil, nil
	}
	if err != nil {
		s.logger.Debug("list cluster dump failed", "prefix", resPrefix, "err", err)
		return nil, nil
	}

	var hcObjs, npObjs []string
	for _, obj := range objects {
		switch {
		case strings.Contains(obj, "/hostedclusters/") && strings.HasSuffix(obj, ".yaml"):
			hcObjs = append(hcObjs, obj)
		case strings.Contains(obj, "/nodepools/") && strings.HasSuffix(obj, ".yaml"):
			npObjs = append(npObjs, obj)
		}
	}

	var clusters []parser.ClusterTiming
	var podSets []clusterPods
	for _, hcObj := range hcObjs {
		hcRaw, err := s.source.FetchObject(ctx, hcObj)
		if err != nil {
			s.logger.Debug("fetch HostedCluster YAML failed", "obj", hcObj, "err", err)
			continue
		}
		ct, err := parser.ParseHostedCluster(variant, hcRaw)
		if err != nil {
			s.logger.Debug("parse HostedCluster YAML failed", "obj", hcObj, "err", err)
			continue
		}

		for _, npObj := range npObjs {
			npRaw, err := s.source.FetchObject(ctx, npObj)
			if err != nil {
				continue
			}
			if len(hcObjs) > 1 && !nodePoolBelongsTo(npRaw, npObj, ct.ClusterName) {
				continue
			}
			if err := parser.ParseNodePool(ct, npRaw); err != nil {
				s.logger.Debug("parse NodePool YAML failed", "obj", npObj, "err", err)
			}
		}

		if pods := s.scrapeControlPlanePods(ctx, dumpDir, hcNamespace, ct); len(pods) > 0 {
			podSets = append(podSets, clusterPods{
				variant:     ct.Variant,
				clusterName: ct.ClusterName,
				pods:        pods,
			})
		}

		clusters = append(clusters, *ct)
	}
	return clusters, podSets
}

// controlPlanePodsPrefix returns the GCS prefix holding a HostedCluster's
// control-plane pod YAMLs inside its cluster dump directory. The control-plane
// namespace is <hcNamespace>-<clusterName>; a v2/v1-dump cluster name that
// already carries the prefix is used as-is.
func controlPlanePodsPrefix(dumpDir, hcNamespace, clusterName string) string {
	if hcNamespace == "" {
		hcNamespace = defaultClusterNamespace
	}
	namespace := clusterName
	if !strings.HasPrefix(namespace, hcNamespace+"-") {
		namespace = hcNamespace + "-" + namespace
	}
	return dumpDir + "namespaces/" + namespace + "/core/pods/"
}

// scrapeControlPlanePods fetches the tracked control-plane pod YAMLs for one
// cluster. Untracked pods and per-pod failures are skipped so a single bad
// object never fails the build scrape.
func (s *Scraper) scrapeControlPlanePods(ctx context.Context, dumpDir, hcNamespace string, ct *parser.ClusterTiming) []parser.PodTiming {
	prefix := controlPlanePodsPrefix(dumpDir, hcNamespace, ct.ClusterName)
	objects, err := s.source.ListObjects(ctx, prefix)
	if errors.Is(err, gcs.ErrNotFound) {
		s.logger.Debug("no control-plane pod directory", "cluster", ct.ClusterName, "prefix", prefix)
		return nil
	}
	if err != nil {
		s.logger.Debug("list control-plane pods failed", "cluster", ct.ClusterName, "prefix", prefix, "err", err)
		return nil
	}

	var pods []parser.PodTiming
	for _, obj := range objects {
		// Only inspect direct pod YAML files under core/pods/, never nested
		// subdirectories like core/pods/logs/.
		if strings.Contains(strings.TrimPrefix(obj, prefix), "/") {
			continue
		}
		if !parser.IsTrackedControlPlanePod(obj) {
			continue
		}
		raw, err := s.source.FetchObject(ctx, obj)
		if err != nil {
			s.logger.Debug("fetch pod YAML failed", "obj", obj, "err", err)
			continue
		}
		pt, err := parser.ParsePodTiming(ct.CreationTime, raw)
		if err != nil {
			s.logger.Debug("parse pod YAML failed", "obj", obj, "err", err)
			continue
		}
		pods = append(pods, *pt)
	}
	parser.MarkPostRolloutPods(pods, initialRolloutEnd(ct.Milestones))
	return pods
}

// initialRolloutEnd returns the moment a cluster's initial version rollout
// completed. Pods created well after it were usually replaced during upgrades
// or e2e tests and must be flagged as flapped. It prefers the synthetic
// InitialVersionRollout milestone derived from version.history and falls back
// to the HostedCluster ClusterVersionAvailable condition when that rollout
// entry is missing (e.g. the run failed before the history completed).
func initialRolloutEnd(milestones []parser.ConditionMilestone) *time.Time {
	var rollout, available *time.Time
	for i := range milestones {
		m := &milestones[i]
		if m.ResourceKind != "HostedCluster" || m.TransitionTime.IsZero() {
			continue
		}
		switch m.Milestone {
		case "InitialVersionRollout":
			rollout = earliestTransition(rollout, m.TransitionTime)
		case "ClusterVersionAvailable":
			available = earliestTransition(available, m.TransitionTime)
		}
	}
	if rollout != nil {
		return rollout
	}
	return available
}

// earliestTransition returns whichever of cur and t happened first, treating a
// nil cur as "no candidate yet".
func earliestTransition(cur *time.Time, t time.Time) *time.Time {
	if cur == nil || t.Before(*cur) {
		tt := t.UTC()
		return &tt
	}
	return cur
}

// savePodTimings persists the collected pod timings. It must run after SaveRun
// so the build's prow_runs row exists for the foreign key.
func (s *Scraper) savePodTimings(ctx context.Context, platform, buildID string, podSets []clusterPods) int {
	saved := 0
	for _, cp := range podSets {
		if err := s.store.SavePodTimings(ctx, buildID, platform, cp.variant, cp.clusterName, cp.pods); err != nil {
			s.logger.Warn("save pod timings failed", "build_id", buildID, "cluster", cp.clusterName, "err", err)
			continue
		}
		saved += len(cp.pods)
	}
	return saved
}

// destroyGuestsLogPath returns the GCS object holding a v2 job's
// destroy-guests harness log.
func destroyGuestsLogPath(prefix, target string) string {
	return fmt.Sprintf("%s/artifacts/%s/destroy-guests/build-log.txt", prefix, target)
}

// destroyLogPath returns the GCS object holding a build's teardown harness log.
// v2 builds write it under destroy-guests/; v1-dump builds (kubevirt) write it
// under destroy/.
func destroyLogPath(prefix string, job config.JobConfig) string {
	if job.EffectiveLayout() == config.LayoutV1Dump {
		return fmt.Sprintf("%s/artifacts/%s/destroy/build-log.txt", prefix, job.Target)
	}
	return destroyGuestsLogPath(prefix, job.Target)
}

// saveTeardownTimings opportunistically imports teardown timings from the
// destroy-guests log. A missing log is expected for non-teardown builds and
// must not fail the scrape. It must run after SaveRun for the foreign key.
func (s *Scraper) saveTeardownTimings(ctx context.Context, job config.JobConfig, buildID, prefix string) int {
	objectPath := destroyLogPath(prefix, job)
	raw, err := s.source.FetchObject(ctx, objectPath)
	if errors.Is(err, gcs.ErrNotFound) {
		s.logger.Debug("no destroy-guests log", "build_id", buildID, "obj", objectPath)
		return 0
	}
	if err != nil {
		s.logger.Debug("fetch destroy-guests log failed", "build_id", buildID, "obj", objectPath, "err", err)
		return 0
	}

	timings := parser.ParseDestroyGuestsLog(job.Platform, raw)
	if len(timings) == 0 {
		return 0
	}
	if job.EffectiveLayout() == config.LayoutV1Dump {
		// v1-dump clusters are labelled with the single implicit variant so
		// teardowns join back to the scraped cluster row.
		for i := range timings {
			timings[i].Variant = defaultV1Variant
		}
	}

	if err := s.store.SaveTeardownTimings(ctx, buildID, timings); err != nil {
		s.logger.Warn("save teardown timings failed", "build_id", buildID, "err", err)
		return 0
	}
	return len(timings)
}

// saveV1E2ETeardowns imports each v1 e2e test variant's destroy.log under its
// variant directory, labelling the timings with that variant so they join back
// to the scraped cluster rows. A variant without a log is expected (e.g. the
// test never reached teardown) and must not fail the build scrape.
func (s *Scraper) saveV1E2ETeardowns(ctx context.Context, job config.JobConfig, buildID string, variants []variantScrape) int {
	var all []parser.TeardownTiming
	for _, v := range variants {
		objectPath := v.prefix + "destroy.log"
		raw, err := s.source.FetchObject(ctx, objectPath)
		if errors.Is(err, gcs.ErrNotFound) {
			s.logger.Debug("no e2e variant destroy log", "build_id", buildID, "obj", objectPath)
			continue
		}
		if err != nil {
			s.logger.Debug("fetch e2e variant destroy log failed", "build_id", buildID, "obj", objectPath, "err", err)
			continue
		}
		timings := parser.ParseDestroyGuestsLog(job.Platform, raw)
		for i := range timings {
			timings[i].Variant = v.variant
		}
		all = append(all, timings...)
	}
	if len(all) == 0 {
		return 0
	}
	if err := s.store.SaveTeardownTimings(ctx, buildID, all); err != nil {
		s.logger.Warn("save teardown timings failed", "build_id", buildID, "err", err)
		return 0
	}
	return len(all)
}

// promMetricsObjectPaths returns the candidate GCS objects holding the
// hypershift-dump-extra Prometheus query_range export (CNTRLPLANE-5186), in
// probe order. Prow's GCS uploader strips the ".gz" suffix but still serves the
// object gzip-encoded, so the unsuffixed name is tried first and the literal
// ".gz" name is a fallback for builds uploaded without that rewrite.
func promMetricsObjectPaths(prefix, target string) []string {
	base := fmt.Sprintf("%s/artifacts/%s/hypershift-dump-extra/artifacts/metrics/hypershift-metrics.json", prefix, target)
	return []string{base, base + ".gz"}
}

// savePromObservations opportunistically imports the hypershift-dump-extra
// metrics export. Builds predating CNTRLPLANE-5186 carry no metrics artifact at
// all, so a not-found result for every candidate is the expected steady state
// and is handled quietly. Any other failure must not fail the build scrape.
func (s *Scraper) savePromObservations(ctx context.Context, buildID string, objectPaths []string) {
	var (
		raw        []byte
		objectPath string
	)
	for _, candidate := range objectPaths {
		data, err := s.source.FetchObject(ctx, candidate)
		if err == nil {
			raw, objectPath = data, candidate
			break
		}
		if errors.Is(err, gcs.ErrNotFound) {
			continue
		}
		s.logger.Warn("fetch prometheus metrics dump failed", "build_id", buildID, "obj", candidate, "err", err)
		return
	}
	if objectPath == "" {
		return
	}

	dump, err := promdump.ParseDump(raw)
	if err != nil {
		s.logger.Warn("parse prometheus metrics dump failed", "build_id", buildID, "obj", objectPath, "err", err)
		return
	}

	if err := s.store.SavePromObservations(ctx, buildID, dump.Observations); err != nil {
		s.logger.Warn("save prometheus observations failed", "build_id", buildID, "err", err)
	}

	if len(dump.Histograms) == 0 {
		return
	}
	writer, ok := s.store.(store.PromHistogramWriter)
	if !ok {
		return
	}
	if err := writer.SavePromHistograms(ctx, buildID, dump.Histograms); err != nil {
		s.logger.Warn("save prometheus histograms failed", "build_id", buildID, "err", err)
	}
}
