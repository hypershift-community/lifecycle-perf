package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/hypershift-community/lifecycle-perf/internal/config"
	"github.com/hypershift-community/lifecycle-perf/internal/metrics"
	"github.com/hypershift-community/lifecycle-perf/internal/openmetrics"
	"github.com/hypershift-community/lifecycle-perf/internal/prreport"
	"github.com/hypershift-community/lifecycle-perf/internal/store"
	"github.com/jackc/pgx/v5"
)

//go:embed web/*
var webFS embed.FS

// ReadStore is the narrow set of persistence operations the HTTP API needs.
// store.Store satisfies it; tests can implement it with an in-memory fake.
type ReadStore interface {
	GetSummary(ctx context.Context, filter store.TrendFilter) (*store.SummaryStats, error)
	GetTrends(ctx context.Context, filter store.TrendFilter) ([]store.TrendPoint, []store.DailyBucket, error)
	GetBreakdown(ctx context.Context, filter store.TrendFilter) ([]store.MilestoneBreakdown, error)
	ListRuns(ctx context.Context, filter store.RunFilter) ([]store.RunRecord, int, error)
	GetRunDetail(ctx context.Context, buildID string) (*store.RunDetail, error)
	ListOpenMetricsSamples(ctx context.Context, days int, excludeFlapped, onlySuccess bool) ([]store.OpenMetricsSample, error)
	GetPRSamples(ctx context.Context, prNumber int, onlySuccess, excludeFlapped bool) ([]prreport.Sample, error)
	GetBaselineStats(ctx context.Context, days int, excludePR int, onlySuccess, excludeFlapped bool) ([]prreport.Baseline, error)
	GetPodBreakdown(ctx context.Context, filter store.TrendFilter) ([]store.PodBreakdownItem, error)
	GetTeardownStats(ctx context.Context, filter store.TrendFilter) ([]store.TeardownStatsItem, []store.TeardownPoint, error)
}

type Server struct {
	store         ReadStore
	sre           store.SREStore
	logger        *slog.Logger
	mux           *http.ServeMux
	metrics       *metrics.Metrics
	publicMetrics bool
	handler       http.Handler
	streams       []config.Stream
	indexHTML     []byte
}

// Option customizes a Server at construction time.
type Option func(*Server)

// WithMetrics attaches a Prometheus endpoint and RED instrumentation. Without
// it the server serves no /metrics route and records no HTTP telemetry.
func WithMetrics(m *metrics.Metrics) Option {
	return func(s *Server) { s.metrics = m }
}

// WithoutPublicMetrics keeps /metrics off the public mux while leaving the RED
// instrumentation in place. Deployments that scrape over the pod network use it
// so the Prometheus exposition, which describes internal capacity and health,
// is never reachable through the public Route.
func WithoutPublicMetrics() Option {
	return func(s *Server) { s.publicMetrics = false }
}

// WithJobs sets the scraped jobs whose (job type, branch) pairs define the
// dashboard streams. Without it the server exposes config.DefaultJobs().
func WithJobs(jobs []config.JobConfig) Option {
	return func(s *Server) { s.streams = config.StreamsFromJobs(jobs) }
}

// New builds an HTTP server. Passing only the store and logger is the original
// two-argument form; options such as WithMetrics are optional. A store that
// also implements store.SREStore automatically gets the richer observability
// endpoints (health status, pass rate, slow mode, phases, variants).
func New(st ReadStore, logger *slog.Logger, opts ...Option) *Server {
	s := &Server{
		store:         st,
		sre:           asSREStore(st),
		logger:        logger,
		mux:           http.NewServeMux(),
		publicMetrics: true,
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.streams == nil {
		s.streams = config.StreamsFromJobs(config.DefaultJobs())
	}
	s.routes()
	s.handler = s.mux
	if s.metrics != nil {
		s.handler = s.metrics.Instrument(s.mux)
	}
	s.handler = securityHeaders(s.handler)
	return s
}

// asSREStore returns the SRE observability view of st when the concrete store
// implements it, and nil otherwise so handlers fall back to the basic ReadStore
// surface.
func asSREStore(st ReadStore) store.SREStore {
	sre, ok := st.(store.SREStore)
	if !ok {
		return nil
	}
	return sre
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /api/v1/summary", s.handleSummary)
	s.mux.HandleFunc("GET /api/v1/trends", s.handleTrends)
	s.mux.HandleFunc("GET /api/v1/breakdown", s.handleBreakdown)
	s.mux.HandleFunc("GET /api/v1/runs", s.handleRuns)
	s.mux.HandleFunc("GET /api/v1/runs/{buildID}", s.handleRunDetail)
	s.mux.HandleFunc("GET /api/v1/pr/{pr}/report", s.handlePRReport)
	s.mux.HandleFunc("GET /api/v1/pods/breakdown", s.handlePodBreakdown)
	s.mux.HandleFunc("GET /api/v1/teardown", s.handleTeardown)
	s.mux.HandleFunc("GET /api/v1/openmetrics", s.handleOpenMetrics)
	s.mux.HandleFunc("GET /api/v1/passrate", s.handlePassRate)
	s.mux.HandleFunc("GET /api/v1/slowmode", s.handleSlowMode)
	s.mux.HandleFunc("GET /api/v1/phases", s.handlePhases)
	s.mux.HandleFunc("GET /api/v1/variants", s.handleVariants)
	s.mux.HandleFunc("GET /api/v1/prommetrics", s.handlePromMetrics)
	s.mux.HandleFunc("GET /api/v1/streams", s.handleStreams)
	if s.metrics != nil && s.publicMetrics {
		s.mux.Handle("GET /metrics", s.metrics.Handler())
	}

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	index, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		panic(err)
	}
	s.indexHTML = index

	// The dashboard is one embedded SPA; these pretty URLs only choose the
	// stream the client preselects, so they all render the same page.
	s.mux.HandleFunc("GET /presubmits/main", s.handleAppIndex)
	s.mux.HandleFunc("GET /periodics/{version}", s.handlePeriodicStream)
	s.mux.Handle("GET /", noCache(http.FileServer(http.FS(sub))))
}

// securityHeaders hardens every browser-facing response: it forbids MIME
// sniffing, framing, and referrer leakage beyond the origin, and opts out of
// browser APIs the dashboard never uses.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		// The CSP pins scripts and styles to this origin plus the Chart.js CDN
		// the dashboard loads, blocks framing outright, and disables plugins
		// and <base> rewriting.
		h.Set("Content-Security-Policy", "default-src 'self'; "+
			"script-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net; "+
			"style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data:; "+
			"connect-src 'self'; "+
			"font-src 'self'; "+
			"frame-ancestors 'none'; "+
			"base-uri 'self'; "+
			"object-src 'none'")
		next.ServeHTTP(w, r)
	})
}

// handleStreams lists the dashboard streams derived from the configured jobs.
func (s *Server) handleStreams(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"streams": nonNil(s.streams)})
}

// handleAppIndex serves the embedded single-page app for a stream route.
func (s *Server) handleAppIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := w.Write(s.indexHTML); err != nil {
		s.logger.Error("writing index html", "err", err)
	}
}

// handlePeriodicStream serves the app for a configured periodic stream and
// 404s unknown versions so a typo never silently renders the wrong data.
func (s *Server) handlePeriodicStream(w http.ResponseWriter, r *http.Request) {
	version := r.PathValue("version")
	for _, stream := range s.streams {
		if stream.JobType == "periodic" && stream.Version == version {
			s.handleAppIndex(w, r)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "stream not found"})
}

// noCache forces browsers to revalidate static assets so a fresh deploy's
// embedded frontend is never shadowed by a cached copy.
func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

// healthResponse is the shared body for /healthz and /readyz. The embedded
// store.HealthStatus flattens the pipeline fields and keeps their JSON tags in
// one place; status is the coarse ok/degraded label the UI branches on.
type healthResponse struct {
	Status string `json:"status"`
	store.HealthStatus
}

// handleHealthz always answers 200: a liveness probe should not flap the pod
// when the database is briefly unreachable, so an unhealthy pipeline is
// reported as a "degraded" body instead of a failure status.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	s.writeHealth(w, r, false)
}

// handleReadyz answers 503 when the database is unreachable so a Service
// endpoint controller stops routing traffic to a node that cannot serve data.
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	s.writeHealth(w, r, true)
}

func (s *Server) writeHealth(w http.ResponseWriter, r *http.Request, ready bool) {
	resp := healthResponse{Status: "ok", HealthStatus: store.HealthStatus{Healthy: true}}
	if s.sre != nil {
		status, err := s.sre.GetHealthStatus(r.Context())
		switch {
		case err != nil:
			if errors.Is(err, context.Canceled) {
				return
			}
			s.logger.Error("health check failed", "err", err)
			resp = healthResponse{Status: "degraded"}
		case status == nil:
			resp = healthResponse{Status: "degraded"}
		default:
			resp.HealthStatus = *status
			if !status.Healthy {
				resp.Status = "degraded"
			}
		}
	}

	code := http.StatusOK
	if ready && resp.Status != "ok" {
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, resp)
}

func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	summary, err := s.store.GetSummary(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// trendsResponse is the trend payload served when the store exposes SRE
// metadata. total/truncated let the UI warn that the point series was capped,
// and base_sha_changes marks where the tested commit moved.
type trendsResponse struct {
	Filter         store.TrendFilter     `json:"filter"`
	Points         []store.TrendPoint    `json:"points"`
	Daily          []store.DailyBucket   `json:"daily"`
	Total          int                   `json:"total"`
	Truncated      bool                  `json:"truncated"`
	BaseSHAChanges []store.BaseSHAChange `json:"base_sha_changes"`
}

func (s *Server) handleTrends(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	if s.sre != nil {
		res, err := s.sre.GetTrendsWithMeta(r.Context(), f)
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if res == nil {
			res = &store.TrendsResult{}
		}
		writeJSON(w, http.StatusOK, trendsResponse{
			Filter:         f,
			Points:         nonNil(res.Points),
			Daily:          nonNil(res.Daily),
			Total:          res.Total,
			Truncated:      res.Truncated,
			BaseSHAChanges: nonNil(res.BaseSHAChanges),
		})
		return
	}

	// Fallback for stores that predate SREStore: the original two-slice shape.
	points, buckets, err := s.store.GetTrends(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"filter":  f,
		"points":  points,
		"buckets": buckets,
	})
}

func (s *Server) handleBreakdown(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	items, err := s.store.GetBreakdown(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"filter": f,
		"items":  items,
	})
}

func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	q := r.URL.Query()
	// Invalid and negative values fall back the same way limit/days do:
	// parseIntDefault returns the fallback for any non-positive number.
	limit := parseIntDefault(q.Get("limit"), store.DefaultRunLimit)
	offset := parseIntDefault(q.Get("offset"), 0)
	limit, offset = store.NormalizeRunPagination(limit, offset)

	runs, total, err := s.store.ListRuns(r.Context(), store.RunFilter{
		Platform:       f.Platform,
		JobType:        f.JobType,
		Branch:         f.Branch,
		JobName:        f.JobName,
		Variant:        f.Variant,
		ReleaseVersion: f.ReleaseVersion,
		Days:           f.Days,
		OnlySuccess:    f.OnlySuccess,
		ExcludeFlapped: f.ExcludeFlapped,
		Limit:          limit,
		Offset:         offset,
	})
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if runs == nil {
		runs = []store.RunRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs":   runs,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}

func (s *Server) handleRunDetail(w http.ResponseWriter, r *http.Request) {
	buildID := r.PathValue("buildID")
	detail, err := s.store.GetRunDetail(r.Context(), buildID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "build not found"})
			return
		}
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// prReportResponse is the JSON shape of a PR performance report. It embeds the
// structured report and adds the Markdown rendering so a client can draw tables
// and offer a copy-ready comment without a second request.
type prReportResponse struct {
	prreport.Report
	Markdown string `json:"markdown"`
}

// handlePRReport compares a pull request's milestone durations against the
// main-branch baseline. JSON is the default; ?format=markdown|md returns the
// raw GitHub-comment Markdown instead.
func (s *Server) handlePRReport(w http.ResponseWriter, r *http.Request) {
	prNum, err := strconv.Atoi(r.PathValue("pr"))
	if err != nil || prNum <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "pr must be a positive integer"})
		return
	}
	f := parseTrendFilter(r)

	samples, err := s.store.GetPRSamples(r.Context(), prNum, f.OnlySuccess, f.ExcludeFlapped)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	baselines, err := s.store.GetBaselineStats(r.Context(), f.Days, prNum, f.OnlySuccess, f.ExcludeFlapped)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}

	report := prreport.Build(prNum, f.Days, samples, baselines)
	markdown := prreport.FormatMarkdown(report)

	if format := r.URL.Query().Get("format"); format == "markdown" || format == "md" {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		if _, err := io.WriteString(w, markdown); err != nil {
			s.logger.Error("writing pr report markdown", "err", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, prReportResponse{Report: report, Markdown: markdown})
}

func (s *Server) handlePodBreakdown(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	items, err := s.store.GetPodBreakdown(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []store.PodBreakdownItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"filter": f,
		"items":  items,
	})
}

func (s *Server) handleTeardown(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	stats, points, err := s.store.GetTeardownStats(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if stats == nil {
		stats = []store.TeardownStatsItem{}
	}
	if points == nil {
		points = []store.TeardownPoint{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"filter": f,
		"stats":  stats,
		"points": points,
	})
}

// handleOpenMetrics synthesizes OpenMetrics 1.0 text from GCS-mined milestone timings
// (compatible with `promtool tsdb create-blocks-from openmetrics`).
func (s *Server) handleOpenMetrics(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	samples, err := s.store.ListOpenMetricsSamples(r.Context(), f.Days, f.ExcludeFlapped, f.OnlySuccess)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}

	w.Header().Set("Content-Type", "application/openmetrics-text; version=1.0.0; charset=utf-8")
	if err := openmetrics.Write(w, samples); err != nil {
		s.logger.Error("writing openmetrics exposition", "err", err)
	}
}

// passRateResponse splits the store's per-platform/overall counts so the UI can
// draw a headline number and a per-platform table from one request.
type passRateResponse struct {
	Filter    store.TrendFilter       `json:"filter"`
	Overall   store.PassRateItem      `json:"overall"`
	Platforms []store.PassRateItem    `json:"platforms"`
	Daily     []store.PassRateDayItem `json:"daily"`
}

func (s *Server) handlePassRate(w http.ResponseWriter, r *http.Request) {
	if !s.requireSRE(w) {
		return
	}
	f := parseTrendFilter(r)
	stats, err := s.sre.GetPassRateStats(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if stats == nil {
		stats = &store.PassRateStats{}
	}
	writeJSON(w, http.StatusOK, passRateResponse{
		Filter:    f,
		Overall:   stats.PassRateItem,
		Platforms: nonNil(stats.Platforms),
		Daily:     nonNil(stats.Daily),
	})
}

// slowModeResponse embeds the store payload so milestone/threshold_sec and the
// three series keep their canonical JSON tags.
type slowModeResponse struct {
	Filter store.TrendFilter `json:"filter"`
	store.SlowModeStats
}

func (s *Server) handleSlowMode(w http.ResponseWriter, r *http.Request) {
	if !s.requireSRE(w) {
		return
	}
	f := parseTrendFilter(r)
	threshold := parsePositiveFloatDefault(r.URL.Query().Get("threshold_sec"), store.DefaultSlowModeThresholdSec)
	stats, err := s.sre.GetSlowModeStats(r.Context(), f, threshold)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if stats == nil {
		stats = &store.SlowModeStats{}
	}
	stats.Platforms = nonNil(stats.Platforms)
	stats.Histogram = nonNil(stats.Histogram)
	stats.WorstRuns = nonNil(stats.WorstRuns)
	writeJSON(w, http.StatusOK, slowModeResponse{Filter: f, SlowModeStats: *stats})
}

func (s *Server) handlePhases(w http.ResponseWriter, r *http.Request) {
	if !s.requireSRE(w) {
		return
	}
	f := parseTrendFilter(r)
	items, err := s.sre.GetPhaseWaterfall(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"filter": f,
		"phases": nonNil(items),
	})
}

func (s *Server) handleVariants(w http.ResponseWriter, r *http.Request) {
	if !s.requireSRE(w) {
		return
	}
	f := parseTrendFilter(r)
	items, err := s.sre.GetVariantStats(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"filter":   f,
		"variants": nonNil(items),
	})
}

// handlePromMetrics serves the hypershift-operator Prometheus summary captured
// by hypershift-dump-extra. Stores that do not implement PromMetricsReader get
// an empty summary rather than a 501 so the dashboard panel stays harmless.
func (s *Server) handlePromMetrics(w http.ResponseWriter, r *http.Request) {
	f := parseTrendFilter(r)
	reader, ok := s.store.(store.PromMetricsReader)
	if !ok {
		writeJSON(w, http.StatusOK, &store.PromMetricsSummary{
			Gauges:     []store.PromGaugeStat{},
			Histograms: []store.PromHistogramStat{},
		})
		return
	}
	summary, err := reader.GetPromMetricsSummary(r.Context(), f)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if summary == nil {
		summary = &store.PromMetricsSummary{}
	}
	summary.Gauges = nonNil(summary.Gauges)
	summary.Histograms = nonNil(summary.Histograms)
	writeJSON(w, http.StatusOK, summary)
}

// requireSRE reports whether the observability endpoints can be served. A store
// without SREStore support yields a 501 rather than a panic or an empty body.
func (s *Server) requireSRE(w http.ResponseWriter) bool {
	if s.sre != nil {
		return true
	}
	writeJSON(w, http.StatusNotImplemented, map[string]string{
		"error": "observability endpoints are not supported by this store",
	})
	return false
}

// parseTrendFilter builds the shared filter every read endpoint accepts so a
// new query parameter is honoured consistently across trends, summary, runs,
// and the SRE dashboards.
func parseTrendFilter(r *http.Request) store.TrendFilter {
	q := r.URL.Query()
	return store.TrendFilter{
		Platform:       q.Get("platform"),
		JobType:        q.Get("job_type"),
		Branch:         q.Get("branch"),
		JobName:        q.Get("job"),
		Variant:        q.Get("variant"),
		ReleaseVersion: q.Get("release_version"),
		Milestone:      q.Get("milestone"),
		Days:           normalizeTrendDays(parseIntDefault(q.Get("days"), defaultTrendDays)),
		ExcludeFlapped: parseBoolDefault(q.Get("exclude_flapped"), true),
		OnlySuccess:    parseBoolDefault(q.Get("only_success"), true),
	}
}

func parseIntDefault(v string, fallback int) int {
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}
	return fallback
}

// Trend lookback bounds. defaultTrendDays matches the dashboard's default
// window; maxTrendDays caps one request the way store.MaxRunLimit caps the
// recent-runs page, so a huge ?days= cannot ask the store for an unbounded scan.
const (
	defaultTrendDays = 30
	maxTrendDays     = 365
)

// normalizeTrendDays clamps a requested lookback window to [1, maxTrendDays],
// substituting defaultTrendDays for non-positive input.
func normalizeTrendDays(days int) int {
	if days <= 0 {
		days = defaultTrendDays
	}
	if days > maxTrendDays {
		days = maxTrendDays
	}
	return days
}

func parseBoolDefault(v string, fallback bool) bool {
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

// parsePositiveFloatDefault returns v when it parses to a positive number and
// the fallback otherwise, so a junk threshold can never disable slow-mode
// reporting.
func parsePositiveFloatDefault(v string, fallback float64) float64 {
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return fallback
	}
	return f
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// writeErr logs the underlying failure and renders a client-safe body. 5xx
// responses return a generic message so database internals never leak to the
// caller; 4xx responses keep their explicit validation text.
func (s *Server) writeErr(w http.ResponseWriter, status int, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	s.logger.Error("http handler error", "status", status, "err", err)
	msg := err.Error()
	if status >= http.StatusInternalServerError {
		msg = "internal server error"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

// nonNil returns an empty slice for nil so JSON clients always receive [] and
// never have to guard against null.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
