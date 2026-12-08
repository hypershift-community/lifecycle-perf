package config

import (
	"os"
	"strconv"
	"strings"
)

// Artifact layout families. A job's Prow build dumps its Hypershift resources
// under one of these directory trees; see scraper for the exact paths.
const (
	// LayoutV2 is the e2e-v2 layout: per-variant dumps under
	// artifacts/<target>/dump/artifacts/<variant>/.
	LayoutV2 = "v2"
	// LayoutV1Dump is the legacy hypershift-dump layout: a single dump under
	// artifacts/<target>/hypershift-dump/artifacts/.
	LayoutV1Dump = "v1-dump"
	// LayoutV1E2E is the legacy e2e layout: per-test-variant dumps under
	// artifacts/<target>/<e2e_step>/artifacts/<variant>/.
	LayoutV1E2E = "v1-e2e"
)

// JobConfig describes a single Prow CI job to scrape.
type JobConfig struct {
	Name     string `json:"name"`
	Platform string `json:"platform"` // "aws", "azure", "gcp", "kubevirt"
	Target   string `json:"target"`   // ci-operator target dir under artifacts/
	JobType  string `json:"job_type"` // "presubmit", "periodic"
	Branch   string `json:"branch"`
	Layout   string `json:"layout,omitempty"` // LayoutV2 (default) or LayoutV1Dump
	// E2EStep names the ci-operator step directory that holds per-test
	// artifacts for LayoutV1E2E jobs, e.g. "hypershift-aws-run-e2e-nested".
	E2EStep string `json:"e2e_step,omitempty"`
}

// EffectiveLayout returns the job's artifact layout, defaulting to LayoutV2 so
// configs predating the layout field keep their original behavior.
func (j JobConfig) EffectiveLayout() string {
	if j.Layout == "" {
		return LayoutV2
	}
	return j.Layout
}

// Stream is a dashboard view over one (job type, branch) slice of the scraped
// jobs. The frontend routes /presubmits/main and /periodics/<version> to the
// same single-page app and uses these fields to preselect the stream filter.
type Stream struct {
	Slug      string            `json:"slug"`
	Path      string            `json:"path"`
	Label     string            `json:"label"`
	Title     string            `json:"title"`
	JobType   string            `json:"job_type"`
	Branch    string            `json:"branch"`
	Version   string            `json:"version,omitempty"`
	Platforms map[string]string `json:"platforms,omitempty"`
	Jobs      []StreamJob       `json:"jobs,omitempty"`
}

// StreamJob is the compact per-job view the dashboard's Source Jobs strip
// renders: just enough to label a filter pill and link out to Prow history.
type StreamJob struct {
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	Target     string `json:"target"`
	Layout     string `json:"layout"`
	HistoryURL string `json:"history_url"`
}

// prowJobHistoryBase is the Prow job-history browser prefix shared by every
// job; only the trailing path differs between periodic and presubmit jobs.
const prowJobHistoryBase = "https://prow.ci.openshift.org/job-history/gs/test-platform-results"

// jobHistoryURL points at the job's Prow history page. Periodics live under
// logs/, while presubmits (the default) live under the pr-logs directory.
func jobHistoryURL(job JobConfig) string {
	if job.JobType == "periodic" {
		return prowJobHistoryBase + "/logs/" + job.Name
	}
	return prowJobHistoryBase + "/pr-logs/directory/" + job.Name
}

// periodicSpec is the compact tuple for one job in a release periodic stream:
// its platform, ci-operator target, artifact layout, and optional e2e step.
type periodicSpec struct {
	platform string
	target   string
	layout   string
	e2eStep  string
}

// periodicStream is one release stream's ordered periodic job set.
type periodicStream struct {
	version string
	specs   []periodicSpec
}

// v2PeriodicSpecs is the e2e-v2 set shared by the 5.2, 5.1, and 5.0 streams.
var v2PeriodicSpecs = []periodicSpec{
	{"aws", "e2e-v2-aws", LayoutV2, ""},
	{"azure", "e2e-v2-azure-self-managed", LayoutV2, ""},
	{"gcp", "e2e-v2-gke", LayoutV2, ""},
	{"kubevirt", "e2e-kubevirt-aws-ovn-csi", LayoutV1Dump, ""},
}

// releasePeriodicStreams lists periodic streams in descending version order.
// 4.22/4.21/4.20 dropped the GCP periodic and run Azure against e2e-aks on the
// legacy layout, so they cover three platforms instead of four.
var releasePeriodicStreams = []periodicStream{
	{version: "5.2", specs: v2PeriodicSpecs},
	{version: "5.1", specs: v2PeriodicSpecs},
	{version: "5.0", specs: v2PeriodicSpecs},
	{version: "4.22", specs: []periodicSpec{
		{"aws", "e2e-v2-aws", LayoutV2, ""},
		{"azure", "e2e-aks", LayoutV1E2E, "hypershift-azure-run-e2e"},
		{"kubevirt", "e2e-kubevirt-aws-ovn-csi", LayoutV1Dump, ""},
	}},
	{version: "4.21", specs: []periodicSpec{
		{"aws", "e2e-aws-ovn", LayoutV1E2E, "hypershift-aws-run-e2e-external"},
		{"azure", "e2e-aks", LayoutV1E2E, "hypershift-azure-run-e2e"},
		{"kubevirt", "e2e-kubevirt-aws-ovn-csi", LayoutV1Dump, ""},
	}},
	{version: "4.20", specs: []periodicSpec{
		{"aws", "e2e-aws-ovn", LayoutV1E2E, "hypershift-aws-run-e2e-nested"},
		{"azure", "e2e-aks", LayoutV1E2E, "hypershift-azure-run-e2e"},
		{"kubevirt", "e2e-kubevirt-aws-ovn-csi", LayoutV1Dump, ""},
	}},
}

// periodicJob expands one release periodic spec into its Prow JobConfig.
func periodicJob(version string, spec periodicSpec) JobConfig {
	branch := "release-" + version
	return JobConfig{
		Name:     "periodic-ci-openshift-hypershift-" + branch + "-periodics-" + spec.target,
		Platform: spec.platform,
		Target:   spec.target,
		JobType:  "periodic",
		Branch:   branch,
		Layout:   spec.layout,
		E2EStep:  spec.e2eStep,
	}
}

// DefaultJobs returns the HyperShift main presubmit jobs followed by every
// release periodic stream in descending version order.
func DefaultJobs() []JobConfig {
	jobs := []JobConfig{
		{
			Name:     "pull-ci-openshift-hypershift-main-e2e-v2-aws",
			Platform: "aws",
			Target:   "e2e-v2-aws",
			JobType:  "presubmit",
			Branch:   "main",
			Layout:   LayoutV2,
		},
		{
			Name:     "pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed",
			Platform: "azure",
			Target:   "e2e-v2-azure-self-managed",
			JobType:  "presubmit",
			Branch:   "main",
			Layout:   LayoutV2,
		},
		{
			Name:     "pull-ci-openshift-hypershift-main-e2e-v2-gke",
			Platform: "gcp",
			Target:   "e2e-v2-gke",
			JobType:  "presubmit",
			Branch:   "main",
			Layout:   LayoutV2,
		},
		{
			Name:     "pull-ci-openshift-hypershift-main-e2e-kubevirt-aws-ovn-reduced",
			Platform: "kubevirt",
			Target:   "e2e-kubevirt-aws-ovn-reduced",
			JobType:  "presubmit",
			Branch:   "main",
			Layout:   LayoutV1Dump,
		},
	}
	for _, stream := range releasePeriodicStreams {
		for _, spec := range stream.specs {
			jobs = append(jobs, periodicJob(stream.version, spec))
		}
	}
	return jobs
}

// StreamsFromJobs groups jobs into dashboard streams, preserving the first
// appearance order of each (job type, branch) pair. Unrecognized pairs are
// skipped so a future job type cannot invent a broken route.
func StreamsFromJobs(jobs []JobConfig) []Stream {
	streams := make([]Stream, 0, len(jobs))
	index := make(map[string]int, len(jobs))
	for _, job := range jobs {
		key := job.JobType + "/" + job.Branch
		if i, ok := index[key]; ok {
			streams[i].Platforms[job.Platform] = job.Target
			streams[i].Jobs = append(streams[i].Jobs, streamJobFor(job))
			continue
		}
		stream, ok := streamForJob(job)
		if !ok {
			continue
		}
		stream.Platforms = map[string]string{job.Platform: job.Target}
		stream.Jobs = []StreamJob{streamJobFor(job)}
		index[key] = len(streams)
		streams = append(streams, stream)
	}
	return streams
}

// streamJobFor projects one scraped job config onto its Source Jobs entry.
func streamJobFor(job JobConfig) StreamJob {
	return StreamJob{
		Name:       job.Name,
		Platform:   job.Platform,
		Target:     job.Target,
		Layout:     job.EffectiveLayout(),
		HistoryURL: jobHistoryURL(job),
	}
}

// DefaultStreams derives the streams for DefaultJobs.
func DefaultStreams() []Stream {
	return StreamsFromJobs(DefaultJobs())
}

// streamForJob maps one job to its dashboard stream, if the (job type, branch)
// pair has a known route.
func streamForJob(job JobConfig) (Stream, bool) {
	if job.JobType == "presubmit" && job.Branch == "main" {
		return Stream{
			Slug:    "main-presubmits",
			Path:    "/",
			Label:   "Main Presubmits",
			Title:   "Main Presubmits (main)",
			JobType: "presubmit",
			Branch:  "main",
		}, true
	}
	if job.JobType == "periodic" && strings.HasPrefix(job.Branch, "release-") {
		version := strings.TrimPrefix(job.Branch, "release-")
		if version == "" {
			return Stream{}, false
		}
		return Stream{
			Slug:    "periodic-" + version,
			Path:    "/periodics/" + version,
			Label:   "OCP " + version + " Periodics",
			Title:   "OCP " + version + " Periodics (" + job.Branch + ")",
			JobType: "periodic",
			Branch:  job.Branch,
			Version: version,
		}, true
	}
	return Stream{}, false
}

type Config struct {
	DatabaseURL string
	ListenAddr  string
	GCSBucket   string
	ProwBaseURL string
	MaxPages    int
	MaxBuilds   int
	Concurrency int
	SkipPending bool
	Jobs        []JobConfig
}

func Load() Config {
	return Config{
		DatabaseURL: envOr("DATABASE_URL", "postgres://hcpperf:hcpperf@localhost:5432/hcpperf?sslmode=disable"),
		ListenAddr:  envOr("LISTEN_ADDR", ":8080"),
		GCSBucket:   envOr("GCS_BUCKET", "test-platform-results-public"),
		ProwBaseURL: strings.TrimRight(envOr("PROW_BASE_URL", "https://prow.ci.openshift.org"), "/"),
		MaxPages:    envInt("SCRAPE_MAX_PAGES", 3),
		MaxBuilds:   envInt("SCRAPE_MAX_BUILDS", 50),
		Concurrency: envInt("SCRAPE_CONCURRENCY", 6),
		SkipPending: envOr("SCRAPE_SKIP_PENDING", "true") == "true",
		Jobs:        DefaultJobs(),
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
