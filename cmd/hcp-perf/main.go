package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/config"
	"github.com/hypershift-community/lifecycle-perf/internal/gcs"
	"github.com/hypershift-community/lifecycle-perf/internal/metrics"
	"github.com/hypershift-community/lifecycle-perf/internal/prreport"
	"github.com/hypershift-community/lifecycle-perf/internal/scraper"
	"github.com/hypershift-community/lifecycle-perf/internal/server"
	"github.com/hypershift-community/lifecycle-perf/internal/store"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "usage: %s <serve|scrape|migrate|pr-report> [flags]\n", os.Args[0])
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg := config.Load()
	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "migrate":
		err = runMigrate(ctx, cfg, logger)
	case "scrape":
		err = runScrape(ctx, cfg, args, logger)
	case "serve":
		err = runServe(ctx, cfg, args, logger)
	case "pr-report":
		err = runPRReport(ctx, cfg, args, logger)
	default:
		err = fmt.Errorf("unknown subcommand %q (expected serve, scrape, migrate, or pr-report)", sub)
	}

	if err != nil {
		logger.Error("command failed", "subcommand", sub, "err", err)
		os.Exit(1)
	}
}

func openStore(ctx context.Context, databaseURL string) (*store.PostgresStore, error) {
	st, err := store.NewPostgres(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(ctx); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

func runMigrate(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	st, err := openStore(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	logger.Info("migrations applied successfully")
	return nil
}

func runScrape(ctx context.Context, cfg config.Config, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("scrape", flag.ExitOnError)
	fs.IntVar(&cfg.MaxPages, "max-pages", cfg.MaxPages, "max Prow job-history pages per job")
	fs.IntVar(&cfg.MaxBuilds, "max-builds", cfg.MaxBuilds, "max builds to inspect per job")
	fs.IntVar(&cfg.Concurrency, "concurrency", cfg.Concurrency, "concurrent build workers")
	rescrape := fs.Bool("rescrape", false, "re-process already-scraped builds to backfill pod and teardown timings")
	if err := fs.Parse(args); err != nil {
		return err
	}

	st, err := openStore(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	gcsClient := gcs.NewClient(cfg.GCSBucket, cfg.ProwBaseURL)
	sc := scraper.New(gcsClient, st, cfg, logger)
	sc.SetRescrape(*rescrape)
	return runScrapeWithLocker(ctx, st, sc, cfg.Jobs, logger)
}

// scrapeRunner is the subset of *scraper.Scraper used by runScrapeWithLocker
// so the locking behavior can be exercised in unit tests without a live
// database or GCS bucket.
type scrapeRunner interface {
	ScrapeJobs(ctx context.Context, jobs []config.JobConfig) (scraper.RunStats, error)
}

// runScrapeWithLocker guards a scrape run with a cross-process lock so that a
// CronJob firing while a manual backfill Job is still running cannot duplicate
// GCS scrapes. When another scraper holds the lock this returns nil so the
// CronJob exits 0 instead of failing and retrying.
func runScrapeWithLocker(ctx context.Context, locker store.ScrapeLocker, sc scrapeRunner, jobs []config.JobConfig, logger *slog.Logger) error {
	release, acquired, err := locker.TryAcquireScrapeLock(ctx)
	if err != nil {
		return err
	}
	if !acquired {
		logger.Info("another scrape is already running; skipping")
		return nil
	}
	defer func() {
		if err := release(ctx); err != nil {
			logger.Error("release scrape lock", "err", err)
		}
	}()

	stats, err := sc.ScrapeJobs(ctx, jobs)
	if err != nil {
		return err
	}
	logger.Info("scrape finished",
		"discovered", stats.Discovered,
		"skipped", stats.Skipped,
		"scraped", stats.Scraped,
		"clusters", stats.Clusters,
		"pod_timings", stats.PodTimings,
		"teardowns", stats.Teardowns,
		"failed", stats.Failed,
	)
	return nil
}

func runPRReport(ctx context.Context, cfg config.Config, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("pr-report", flag.ExitOnError)
	pr := fs.Int("pr", 0, "pull request number to report on (required)")
	days := fs.Int("days", 30, "baseline window in days")
	format := fs.String("format", "markdown", "output format: markdown or json")
	onlySuccess := fs.Bool("only-success", true, "restrict to successful runs")
	excludeFlapped := fs.Bool("exclude-flapped", true, "exclude flapped tests")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pr <= 0 {
		return fmt.Errorf("pr-report requires -pr with a positive pull request number")
	}
	if *format != "markdown" && *format != "json" {
		return fmt.Errorf("unsupported -format %q (expected markdown or json)", *format)
	}

	st, err := openStore(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	samples, err := st.GetPRSamples(ctx, *pr, *onlySuccess, *excludeFlapped)
	if err != nil {
		return fmt.Errorf("get PR samples: %w", err)
	}
	baselines, err := st.GetBaselineStats(ctx, *days, *pr, *onlySuccess, *excludeFlapped)
	if err != nil {
		return fmt.Errorf("get baseline stats: %w", err)
	}

	report := prreport.Build(*pr, *days, samples, baselines)
	if *format == "json" {
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal report: %w", err)
		}
		fmt.Println(string(raw))
		return nil
	}
	fmt.Println(prreport.FormatMarkdown(report))
	return nil
}

func runServe(ctx context.Context, cfg config.Config, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	metricsListen := fs.String("metrics-listen", "", "optional internal listen address for /metrics (e.g. :9090); empty serves /metrics on the main listener")
	if err := fs.Parse(args); err != nil {
		return err
	}

	st, err := openStore(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	m := metrics.New(buildMetricsSnapshotProvider(st))

	opts := []server.Option{server.WithMetrics(m), server.WithJobs(cfg.Jobs)}
	if *metricsListen != "" {
		// Keep the Prometheus exposition off the public Route; it is scraped
		// over the pod network from the dedicated listener below instead.
		opts = append(opts, server.WithoutPublicMetrics())
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           server.New(st, logger, opts...),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	servers := []*http.Server{srv}
	if *metricsListen != "" {
		servers = append(servers, newMetricsHTTPServer(*metricsListen, m))
	}

	// Shutdown is idempotent: both the signal handler and a failing listener
	// race to stop the process, and only the first caller should wait.
	var shutdownOnce sync.Once
	shutDown := func() {
		shutdownOnce.Do(func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for _, s := range servers {
				if err := s.Shutdown(shutdownCtx); err != nil {
					logger.Error("shutdown HTTP server", "addr", s.Addr, "err", err)
				}
			}
		})
	}
	go func() {
		<-ctx.Done()
		shutDown()
	}()

	serveErrs := make(chan error, len(servers))
	for _, s := range servers {
		go func(s *http.Server) { serveErrs <- s.ListenAndServe() }(s)
	}

	logger.Info("serving HTTP dashboard", "addr", srv.Addr)
	if len(servers) > 1 {
		logger.Info("serving internal metrics", "addr", servers[1].Addr)
	}

	var serveErr error
	for range servers {
		err := <-serveErrs
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "err", err)
			if serveErr == nil {
				serveErr = err
			}
		}
		// Either the process is shutting down or a sibling listener died;
		// stop everything so this command returns instead of hanging on a
		// half-live pair of servers.
		shutDown()
	}
	return serveErr
}

// newMetricsHTTPServer builds the dedicated internal listener that serves only
// /metrics. It exists so a scrape path never has to be exposed on the public
// Route, and it carries timeouts defensive enough for a background scraper.
func newMetricsHTTPServer(addr string, m *metrics.Metrics) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

// metricsWindowDays is the rolling window the Prometheus exporter aggregates
// over. It matches the dashboard default so a Grafana panel and the UI agree
// on what "the last month" means.
const metricsWindowDays = 30

// exportedMilestones are the lifecycle transitions rendered as quantile
// series. Keeping the list short bounds the label cardinality Grafana stores.
var exportedMilestones = []string{"InitialVersionRollout", "Available", "Ready"}

// buildMetricsSnapshotProvider adapts the SRE store into the low-cardinality
// snapshot the /metrics endpoint renders. Failures degrade rather than abort:
// a database that is down still produces a valid exposition with db_up 0, and
// a single failing sub-query only drops its own series.
func buildMetricsSnapshotProvider(st store.SREStore) metrics.SnapshotProvider {
	return metrics.SnapshotProviderFunc(func(ctx context.Context) (metrics.Snapshot, error) {
		snap := metrics.Snapshot{}

		health, err := st.GetHealthStatus(ctx)
		if err != nil || health == nil {
			return snap, nil
		}
		snap.DBUp = health.Healthy
		if health.LastScrapedAt != nil {
			snap.LastScrapedAt = *health.LastScrapedAt
		}
		if health.NewestRunStartedAt != nil {
			snap.NewestRunAt = *health.NewestRunStartedAt
		}
		if health.ScrapeLagSeconds != nil {
			snap.ScrapeLagSec = *health.ScrapeLagSeconds
		}
		snap.Pool = poolStats(st.PoolStats())

		filter := store.TrendFilter{
			Days:           metricsWindowDays,
			ExcludeFlapped: true,
			OnlySuccess:    true,
		}
		if passRate, err := st.GetPassRateStats(ctx, filter); err == nil && passRate != nil {
			snap.Platforms = platformOutcomes(passRate)
		}
		if slow, err := st.GetSlowModeStats(ctx, filter, store.DefaultSlowModeThresholdSec); err == nil && slow != nil {
			snap.SlowModes = slowModeRatios(slow)
		}
		snap.Milestones = milestoneQuantiles(ctx, st, filter)
		return snap, nil
	})
}

func poolStats(p store.PoolMetrics) metrics.PoolStats {
	return metrics.PoolStats{
		AcquiredConns: p.AcquiredConns,
		IdleConns:     p.IdleConns,
		TotalConns:    p.TotalConns,
		MaxConns:      p.MaxConns,
	}
}

func platformOutcomes(stats *store.PassRateStats) []metrics.PlatformOutcomes {
	out := make([]metrics.PlatformOutcomes, 0, len(stats.Platforms))
	for _, item := range stats.Platforms {
		out = append(out, metrics.PlatformOutcomes{
			Platform:      item.Platform,
			Success:       int64(item.Success),
			Failure:       int64(item.Failure),
			Aborted:       int64(item.Aborted),
			NoClusters:    int64(item.NoClusters),
			PassRateRatio: item.PassRatePct / 100,
		})
	}
	return out
}

func slowModeRatios(stats *store.SlowModeStats) []metrics.SlowModeRatio {
	out := make([]metrics.SlowModeRatio, 0, len(stats.Platforms))
	for _, item := range stats.Platforms {
		out = append(out, metrics.SlowModeRatio{
			Platform:   item.Platform,
			SlowRatio:  item.SlowPct / 100,
			SlowCount:  int64(item.SlowCount),
			TotalCount: int64(item.Total),
		})
	}
	return out
}

func milestoneQuantiles(ctx context.Context, st store.SREStore, filter store.TrendFilter) []metrics.MilestoneQuantiles {
	var out []metrics.MilestoneQuantiles
	for _, milestone := range exportedMilestones {
		filter.Milestone = milestone
		items, err := st.GetVariantStats(ctx, filter)
		if err != nil {
			continue
		}
		for _, item := range items {
			out = append(out, metrics.MilestoneQuantiles{
				Platform:  item.Platform,
				Variant:   item.Variant,
				Milestone: milestone,
				P50Sec:    item.P50Sec,
				P95Sec:    item.P95Sec,
				Samples:   int64(item.Samples),
			})
		}
	}
	return out
}
