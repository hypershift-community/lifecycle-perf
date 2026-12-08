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
)

// JobConfig describes a single Prow CI job to scrape.
type JobConfig struct {
	Name     string `json:"name"`
	Platform string `json:"platform"` // "aws", "azure", "gcp", "kubevirt"
	Target   string `json:"target"`   // ci-operator target dir under artifacts/
	JobType  string `json:"job_type"` // "presubmit", "periodic"
	Branch   string `json:"branch"`
	Layout   string `json:"layout,omitempty"` // LayoutV2 (default) or LayoutV1Dump
}

// EffectiveLayout returns the job's artifact layout, defaulting to LayoutV2 so
// configs predating the layout field keep their original behavior.
func (j JobConfig) EffectiveLayout() string {
	if j.Layout == "" {
		return LayoutV2
	}
	return j.Layout
}

// DefaultJobs returns the HyperShift main presubmit jobs to scrape.
func DefaultJobs() []JobConfig {
	return []JobConfig{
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
