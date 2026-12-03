package config

import (
	"os"
	"strconv"
	"strings"
)

// JobConfig describes a single Prow CI job to scrape.
type JobConfig struct {
	Name     string `json:"name"`
	Platform string `json:"platform"` // "aws", "azure"
	Target   string `json:"target"`   // ci-operator target dir under artifacts/
	JobType  string `json:"job_type"` // "presubmit", "periodic"
	Branch   string `json:"branch"`
}

// DefaultJobs returns the initial HyperShift v2 presubmit jobs on main.
func DefaultJobs() []JobConfig {
	return []JobConfig{
		{
			Name:     "pull-ci-openshift-hypershift-main-e2e-v2-aws",
			Platform: "aws",
			Target:   "e2e-v2-aws",
			JobType:  "presubmit",
			Branch:   "main",
		},
		{
			Name:     "pull-ci-openshift-hypershift-main-e2e-v2-azure-self-managed",
			Platform: "azure",
			Target:   "e2e-v2-azure-self-managed",
			JobType:  "presubmit",
			Branch:   "main",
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
