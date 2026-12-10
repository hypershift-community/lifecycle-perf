package store

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hypershift-community/lifecycle-perf/internal/parser"
	"github.com/hypershift-community/lifecycle-perf/internal/promdump"
	"github.com/hypershift-community/lifecycle-perf/internal/prreport"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/001_init.sql
var migration001InitSQL string

//go:embed migrations/002_prom_observations.sql
var migration002PromObservationsSQL string

//go:embed migrations/003_pod_and_teardown.sql
var migration003PodAndTeardownSQL string

//go:embed migrations/004_sre_observability.sql
var migration004SREObservabilitySQL string

//go:embed migrations/005_scraper_heartbeat.sql
var migration005ScraperHeartbeatSQL string

//go:embed migrations/006_prom_histograms.sql
var migration006PromHistogramsSQL string

//go:embed migrations/007_stream_filtering.sql
var migration007StreamFilteringSQL string

type migration struct {
	name string
	sql  string
}

// migrations are applied in order and each file is idempotent.
var migrations = []migration{
	{name: "001_init.sql", sql: migration001InitSQL},
	{name: "002_prom_observations.sql", sql: migration002PromObservationsSQL},
	{name: "003_pod_and_teardown.sql", sql: migration003PodAndTeardownSQL},
	{name: "004_sre_observability.sql", sql: migration004SREObservabilitySQL},
	{name: "005_scraper_heartbeat.sql", sql: migration005ScraperHeartbeatSQL},
	{name: "006_prom_histograms.sql", sql: migration006PromHistogramsSQL},
	{name: "007_stream_filtering.sql", sql: migration007StreamFilteringSQL},
}

type PostgresStore struct {
	pool *pgxpool.Pool
}

var (
	_ ScrapeLocker            = (*PostgresStore)(nil)
	_ SREStore                = (*PostgresStore)(nil)
	_ ScrapeHeartbeatRecorder = (*PostgresStore)(nil)
	_ PromHistogramWriter     = (*PostgresStore)(nil)
	_ PromMetricsReader       = (*PostgresStore)(nil)
)

func NewPostgres(ctx context.Context, databaseURL string) (*PostgresStore, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	tunePoolConfig(cfg)

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return &PostgresStore{pool: pool}, nil
}

// poolStatementTimeoutMS bounds every statement the pool issues so a runaway
// dashboard query cannot pin a connection (and the shared database) forever.
const poolStatementTimeoutMS = "30000"

const (
	// poolMaxConnIdleTime recycles idle connections sooner than pgx's default.
	poolMaxConnIdleTime = 5 * time.Minute
	// pgxDefaultMaxConnIdleTime is pgx's own default, used to tell "unset" from
	// an operator's explicit pool_max_conn_idle_time in the URL.
	pgxDefaultMaxConnIdleTime = 30 * time.Minute
)

// tunePoolConfig applies the health-center's pool policy: a small bounded pool,
// recycled connections, idle connections returned quickly, and a server-side
// statement timeout. An operator-supplied statement_timeout in the URL wins.
func tunePoolConfig(cfg *pgxpool.Config) {
	cfg.MaxConns = 12
	cfg.MinConns = 1
	cfg.MaxConnLifetime = 30 * time.Minute
	if cfg.MaxConnIdleTime == pgxDefaultMaxConnIdleTime {
		cfg.MaxConnIdleTime = poolMaxConnIdleTime
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string, 1)
	}
	if _, ok := cfg.ConnConfig.RuntimeParams["statement_timeout"]; !ok {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = poolStatementTimeoutMS
	}
}

func (s *PostgresStore) Close() {
	s.pool.Close()
}

// scrapeAdvisoryLockKey is the constant key for the PostgreSQL session-level
// advisory lock guarding scraper runs. It must never change: every scraper
// process (CronJob, manual backfill Job) has to agree on the same value.
const scrapeAdvisoryLockKey int64 = 0x6873706572666c6b // "hsperflk"

// scrapeLockReleaseTimeout bounds the unlock call once the caller's context is
// no longer usable (for example when a SIGTERM canceled the scrape).
const scrapeLockReleaseTimeout = 5 * time.Second

// advisoryLockConn is the subset of *pgxpool.Conn used to release the scrape
// lock. Holding an interface here lets the release path be unit tested without
// a live PostgreSQL server.
type advisoryLockConn interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	// forceClose discards the connection so the server ends the session and
	// drops any advisory lock still held on it.
	forceClose()
	Release()
}

// poolAdvisoryLockConn adapts *pgxpool.Conn to advisoryLockConn.
type poolAdvisoryLockConn struct {
	conn *pgxpool.Conn
}

var _ advisoryLockConn = poolAdvisoryLockConn{}

func (c poolAdvisoryLockConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.conn.Exec(ctx, sql, args...)
}

func (c poolAdvisoryLockConn) Release() {
	c.conn.Release()
}

// forceClose hijacks and closes the underlying session. A connection that
// still held the scrape lock must never go back into the pool, otherwise every
// later scrape would fail to acquire it.
func (c poolAdvisoryLockConn) forceClose() {
	raw := c.conn.Hijack()
	if raw == nil {
		return
	}
	_ = raw.Close(context.Background())
}

// TryAcquireScrapeLock implements ScrapeLocker using a PostgreSQL
// session-level advisory lock. Session-level advisory locks belong to the
// connection that took them, so the returned release closure must run
// pg_advisory_unlock on the same *pgxpool.Conn; that connection is checked out
// of the pool for the whole scrape and only returned by release.
func (s *PostgresStore) TryAcquireScrapeLock(ctx context.Context) (func(context.Context) error, bool, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("acquire connection for scrape lock: %w", err)
	}

	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, scrapeAdvisoryLockKey).Scan(&acquired); err != nil {
		conn.Release()
		return nil, false, fmt.Errorf("try scrape advisory lock: %w", err)
	}
	if !acquired {
		conn.Release()
		return nil, false, nil
	}

	return newScrapeLockRelease(poolAdvisoryLockConn{conn: conn}, scrapeAdvisoryLockKey), true, nil
}

// newScrapeLockRelease builds an idempotent unlock function for the given
// held connection. The first call unlocks and releases the connection; later
// calls do not touch the connection again and return the first call's result.
func newScrapeLockRelease(conn advisoryLockConn, key int64) func(context.Context) error {
	var once sync.Once
	var releaseErr error
	return func(releaseCtx context.Context) error {
		once.Do(func() {
			if releaseCtx == nil || releaseCtx.Err() != nil {
				var cancel context.CancelFunc
				releaseCtx, cancel = context.WithTimeout(context.Background(), scrapeLockReleaseTimeout)
				defer cancel()
			}
			if _, err := conn.Exec(releaseCtx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
				releaseErr = fmt.Errorf("release scrape advisory lock: %w", err)
				conn.forceClose()
				return
			}
			conn.Release()
		})
		return releaseErr
	}
}

func (s *PostgresStore) Migrate(ctx context.Context) error {
	for _, m := range migrations {
		if _, err := s.pool.Exec(ctx, m.sql); err != nil {
			return fmt.Errorf("apply %s: %w", m.name, err)
		}
	}
	return nil
}

// RecordScrapeHeartbeat upserts the single scraper_heartbeat row with the time
// the scraper finished a clean discovery pass and the pass's counters. A zero
// "at" defaults to now so callers can omit the clock.
func (s *PostgresStore) RecordScrapeHeartbeat(ctx context.Context, at time.Time, discovered, scraped, failed int) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO scraper_heartbeat (id, last_scraped_at, discovered, scraped, failed)
		VALUES (1, $1, $2, $3, $4)
		ON CONFLICT (id) DO UPDATE SET
			last_scraped_at = EXCLUDED.last_scraped_at,
			discovered      = EXCLUDED.discovered,
			scraped         = EXCLUDED.scraped,
			failed          = EXCLUDED.failed
	`, at, discovered, scraped, failed)
	if err != nil {
		return fmt.Errorf("record scraper heartbeat: %w", err)
	}
	return nil
}

func (s *PostgresStore) HasBuild(ctx context.Context, buildID string) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM prow_runs WHERE build_id = $1)`, buildID).Scan(&exists)
	return exists, err
}

func (s *PostgresStore) SaveRun(ctx context.Context, run RunRecord, clusters []parser.ClusterTiming) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, `
		INSERT INTO prow_runs (
			build_id, job_name, job_type, platform, branch,
			pr_number, pr_author, pr_title, base_sha, head_sha,
			result, started_at, duration_seconds, spyglass_url, gcs_prefix,
			cluster_count, scraped_at
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, $10,
			$11, $12, $13, $14, $15,
			$16, NOW()
		)
		ON CONFLICT (build_id) DO UPDATE SET
			result = EXCLUDED.result,
			duration_seconds = EXCLUDED.duration_seconds,
			cluster_count = EXCLUDED.cluster_count,
			scraped_at = NOW()
	`,
		run.BuildID, run.JobName, run.JobType, run.Platform, run.Branch,
		run.PRNumber, run.PRAuthor, run.PRTitle, run.BaseSHA, run.HeadSHA,
		run.Result, run.StartedAt, run.DurationSeconds, run.SpyglassURL, run.GCSPrefix,
		len(clusters),
	)
	if err != nil {
		return fmt.Errorf("upsert prow_run %s: %w", run.BuildID, err)
	}

	for _, ct := range clusters {
		platform := ct.Platform
		if platform == "" {
			platform = run.Platform
		}
		var clusterID int64
		err := tx.QueryRow(ctx, `
			INSERT INTO cluster_timings (
				build_id, variant, cluster_name, platform, topology, release_version,
				creation_time, control_plane_ready_sec, initial_version_ready_sec, nodepool_ready_sec
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (build_id, cluster_name) DO UPDATE SET
				variant = EXCLUDED.variant,
				topology = EXCLUDED.topology,
				release_version = EXCLUDED.release_version,
				control_plane_ready_sec = EXCLUDED.control_plane_ready_sec,
				initial_version_ready_sec = EXCLUDED.initial_version_ready_sec,
				nodepool_ready_sec = EXCLUDED.nodepool_ready_sec
			RETURNING id
		`,
			run.BuildID, ct.Variant, ct.ClusterName, platform, ct.Topology, ct.ReleaseVersion,
			ct.CreationTime, ct.ControlPlaneReadySec, ct.InitialVersionReadySec, ct.NodePoolReadySec,
		).Scan(&clusterID)
		if err != nil {
			return fmt.Errorf("upsert cluster_timing %s/%s: %w", run.BuildID, ct.ClusterName, err)
		}

		for _, m := range ct.Milestones {
			_, err := tx.Exec(ctx, `
				INSERT INTO milestone_timings (
					cluster_id, build_id, resource_kind, resource_name, milestone,
					prom_metric_name, status, transition_time, duration_seconds, flapped_likely
				) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				ON CONFLICT (cluster_id, resource_kind, resource_name, milestone) DO UPDATE SET
					status = EXCLUDED.status,
					transition_time = EXCLUDED.transition_time,
					duration_seconds = EXCLUDED.duration_seconds,
					flapped_likely = EXCLUDED.flapped_likely
			`,
				clusterID, run.BuildID, m.ResourceKind, m.ResourceName, m.Milestone,
				m.PromMetricName, m.Status, m.TransitionTime, m.DurationSeconds, m.FlappedLikely,
			)
			if err != nil {
				return fmt.Errorf("upsert milestone %s/%s: %w", ct.ClusterName, m.Milestone, err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) SavePromObservations(ctx context.Context, buildID string, obs []promdump.Observation) error {
	if len(obs) == 0 {
		return nil
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin prom observations tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, o := range obs {
		_, err := tx.Exec(ctx, `
			INSERT INTO prom_observations (
				build_id, metric_name, cluster_namespace, cluster_name,
				variant, "condition", resource_kind, value_seconds, observed_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (build_id, metric_name, cluster_namespace, cluster_name, "condition") DO UPDATE SET
				variant = EXCLUDED.variant,
				resource_kind = EXCLUDED.resource_kind,
				value_seconds = EXCLUDED.value_seconds,
				observed_at = EXCLUDED.observed_at
		`,
			buildID, o.MetricName, o.ClusterNamespace, o.ClusterName,
			o.Variant, o.Condition, o.ResourceKind, o.ValueSeconds, o.ObservedAt,
		)
		if err != nil {
			return fmt.Errorf("upsert prom observation %s/%s: %w", buildID, o.MetricName, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit prom observations tx: %w", err)
	}
	return nil
}

// sqlFilter accumulates WHERE predicates together with their positional
// arguments so several queries can share a single set of $N placeholders.
type sqlFilter struct {
	clauses []string
	args    []any
}

// and appends cond to the filter, substituting each "?" with the next $N
// placeholder and binding args positionally.
func (f *sqlFilter) and(cond string, args ...any) {
	for _, arg := range args {
		f.args = append(f.args, arg)
		cond = strings.Replace(cond, "?", fmt.Sprintf("$%d", len(f.args)), 1)
	}
	f.clauses = append(f.clauses, cond)
}

func (f *sqlFilter) clone() *sqlFilter {
	return &sqlFilter{
		clauses: append([]string(nil), f.clauses...),
		args:    append([]any(nil), f.args...),
	}
}

// where renders the accumulated predicates as a WHERE clause, or "" when empty.
func (f *sqlFilter) where() string {
	if len(f.clauses) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(f.clauses, " AND ")
}

// releaseStream is a normalized "<major>.<minor>" release stream, e.g. the
// "5.2" that every 5.2.x CI tag belongs to.
type releaseStream struct {
	major int
	minor int
}

// String renders the stream as "<major>.<minor>".
func (s releaseStream) String() string {
	return strconv.Itoa(s.major) + "." + strconv.Itoa(s.minor)
}

// parseDecimal reports whether s is a non-negative decimal integer and returns
// its value.
func parseDecimal(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// releaseStreamOf parses a leading "<major>.<minor>" from v. It succeeds only
// when the two integers are followed by end-of-string, "." or "-", so
// "5.2.0-0.ci-2026-12-08" and "5.2" both yield 5.2 while "5.20" is not
// confused with "5.2". rest is whatever followed the minor component.
func releaseStreamOf(v string) (stream releaseStream, rest string, ok bool) {
	dot := strings.IndexByte(v, '.')
	if dot < 1 {
		return releaseStream{}, "", false
	}
	major, ok := parseDecimal(v[:dot])
	if !ok {
		return releaseStream{}, "", false
	}
	tail := v[dot+1:]
	end := 0
	for end < len(tail) && tail[end] >= '0' && tail[end] <= '9' {
		end++
	}
	minor, ok := parseDecimal(tail[:end])
	if !ok {
		return releaseStream{}, "", false
	}
	rest = tail[end:]
	if rest != "" && rest[0] != '.' && rest[0] != '-' {
		return releaseStream{}, "", false
	}
	return releaseStream{major: major, minor: minor}, rest, true
}

// isMinorReleaseVersion reports whether rv names a release stream rather than a
// concrete tag: exactly "<major>.<minor>" with two decimal integers.
func isMinorReleaseVersion(rv string) bool {
	_, rest, ok := releaseStreamOf(strings.TrimSpace(rv))
	return ok && rest == ""
}

// normalizeReleaseMinor collapses a concrete tag such as
// "5.2.0-0.ci-2026-12-08-094914-test-ci-op-r4sg48sv-latest" to its stream
// "5.2". Values without a "<major>.<minor>" prefix are returned trimmed and
// unchanged.
func normalizeReleaseMinor(v string) string {
	v = strings.TrimSpace(v)
	if stream, _, ok := releaseStreamOf(v); ok {
		return stream.String()
	}
	return v
}

// normalizeReleaseVersions maps raw cluster release tags to their deduplicated
// release streams, ordered newest-first numerically by (major, minor) so that
// "4.21" sorts above "4.9". Non-version fallbacks follow, ascending. The
// result is never nil.
func normalizeReleaseVersions(raw []string) []string {
	streams := make([]releaseStream, 0, len(raw))
	fallbacks := make([]string, 0)
	seen := make(map[string]bool, len(raw))
	for _, v := range raw {
		stream, _, ok := releaseStreamOf(strings.TrimSpace(v))
		key := normalizeReleaseMinor(v)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if ok {
			streams = append(streams, stream)
		} else {
			fallbacks = append(fallbacks, key)
		}
	}
	sort.Slice(streams, func(i, j int) bool {
		if streams[i].major != streams[j].major {
			return streams[i].major > streams[j].major
		}
		return streams[i].minor > streams[j].minor
	})
	sort.Strings(fallbacks)
	out := make([]string, 0, len(streams)+len(fallbacks))
	for _, stream := range streams {
		out = append(out, stream.String())
	}
	return append(out, fallbacks...)
}

// releaseVersionSQL renders the release_version predicate for col, or "" when
// no filter is requested. A minor stream such as "5.2" matches the exact value
// or any value prefixed with "5.2.", whose "." boundary keeps "5.2" from
// matching "5.20.0". A concrete version such as "4.19.0" or a full CI tag
// matches exactly, keeping direct API callers and stored tags working.
func releaseVersionSQL(col, rv string) (string, []any) {
	rv = strings.TrimSpace(rv)
	if rv == "" || rv == "all" {
		return "", nil
	}
	if isMinorReleaseVersion(rv) {
		return "(" + col + " = ? OR " + col + " LIKE ?)", []any{rv, rv + ".%"}
	}
	return col + " = ?", []any{rv}
}

// appendReleaseVersionFilter adds the release_version predicate for col to f.
func appendReleaseVersionFilter(f *sqlFilter, col, rv string) {
	if cond, args := releaseVersionSQL(col, rv); cond != "" {
		f.and(cond, args...)
	}
}

func (s *PostgresStore) GetSummary(ctx context.Context, filter TrendFilter) (*SummaryStats, error) {
	days := filter.Days
	if days <= 0 {
		days = 30
	}
	out := &SummaryStats{
		PlatformSummary:          []PlatformSummaryItem{},
		AvailableJobs:            []string{},
		AvailableReleaseVersions: []string{},
		AvailableVariant:         []VariantOption{},
		AvailableMiles:           []MilestoneOption{},
	}

	// Option lists are scoped by the time window and success filter only.
	// Narrowing them by platform/variant would leave the dashboard dropdowns
	// without the other choices they need to render.
	scope := &sqlFilter{}
	scope.and("r.started_at >= NOW() - make_interval(days => ?)", days)
	jobTypeBranchFilterSQL(scope, trendFilterValues(filter), "r")
	if filter.OnlySuccess {
		scope.and("r.result = 'SUCCESS'")
	}

	// Run-level metrics additionally honour the platform, job, release and
	// variant selection. Variant and release are matched through the run's
	// cluster timings so a multi-variant run is not dropped.
	runScope := scope.clone()
	if filter.Platform != "" && filter.Platform != "all" {
		runScope.and("r.platform = ?", filter.Platform)
	}
	if filter.JobName != "" && filter.JobName != "all" {
		runScope.and("r.job_name = ?", filter.JobName)
	}
	runVariantFilterSQL(runScope, trendFilterValues(filter), "r")
	runReleaseFilterSQL(runScope, trendFilterValues(filter), "r")

	// Cluster-level aggregates match the cluster columns directly so only the
	// selected variant/release's clusters contribute to counts and percentiles.
	// ExcludeFlapped applies to individual milestone rows (not whole runs or
	// clusters), since nearly every real e2e run has at least one post-rollout
	// condition transition on one of its clusters.
	clusterScope := scope.clone()
	if filter.Platform != "" && filter.Platform != "all" {
		clusterScope.and("r.platform = ?", filter.Platform)
	}
	if filter.JobName != "" && filter.JobName != "all" {
		clusterScope.and("r.job_name = ?", filter.JobName)
	}
	clusterFilterSQL(clusterScope, trendFilterValues(filter), "ct")

	milestoneCountScope := clusterScope.clone()
	if filter.ExcludeFlapped {
		milestoneCountScope.and("NOT mt.flapped_likely")
	}

	runWhere := runScope.where()
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM prow_runs r`+runWhere+`),
			GREATEST(
				(SELECT MAX(r.scraped_at) FROM prow_runs r`+runWhere+`),
				(SELECT last_scraped_at FROM scraper_heartbeat WHERE id = 1)
			),
			(SELECT MIN(r.started_at) FROM prow_runs r`+runWhere+`),
			(SELECT MAX(r.started_at) FROM prow_runs r`+runWhere+`)
	`, runScope.args...).Scan(&out.TotalRuns, &out.LastScrapedAt, &out.OldestRunAt, &out.NewestRunAt)
	if err != nil {
		return nil, fmt.Errorf("query run totals: %w", err)
	}

	err = s.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM cluster_timings ct JOIN prow_runs r ON r.build_id = ct.build_id`+clusterScope.where(),
		clusterScope.args...,
	).Scan(&out.TotalClusters)
	if err != nil {
		return nil, fmt.Errorf("query cluster total: %w", err)
	}
	err = s.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM milestone_timings mt JOIN cluster_timings ct ON ct.id = mt.cluster_id JOIN prow_runs r ON r.build_id = mt.build_id`+milestoneCountScope.where(),
		milestoneCountScope.args...,
	).Scan(&out.TotalMilestones)
	if err != nil {
		return nil, fmt.Errorf("query milestone total: %w", err)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT
			r.platform,
			COUNT(DISTINCT r.build_id) AS run_count,
			COUNT(ct.id) AS cluster_count,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY ct.control_plane_ready_sec) FILTER (WHERE ct.control_plane_ready_sec IS NOT NULL),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY ct.control_plane_ready_sec) FILTER (WHERE ct.control_plane_ready_sec IS NOT NULL),
			percentile_cont(0.50) WITHIN GROUP (ORDER BY ct.initial_version_ready_sec) FILTER (WHERE ct.initial_version_ready_sec IS NOT NULL),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY ct.initial_version_ready_sec) FILTER (WHERE ct.initial_version_ready_sec IS NOT NULL),
			percentile_cont(0.50) WITHIN GROUP (ORDER BY ct.nodepool_ready_sec) FILTER (WHERE ct.nodepool_ready_sec IS NOT NULL),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY ct.nodepool_ready_sec) FILTER (WHERE ct.nodepool_ready_sec IS NOT NULL)
		FROM prow_runs r
		LEFT JOIN cluster_timings ct ON ct.build_id = r.build_id`+clusterScope.where()+`
		GROUP BY r.platform
		ORDER BY r.platform
	`, clusterScope.args...)
	if err != nil {
		return nil, fmt.Errorf("query platform summary: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item PlatformSummaryItem
		if err := rows.Scan(
			&item.Platform, &item.RunCount, &item.ClusterCount,
			&item.P50ControlPlaneSec, &item.P95ControlPlaneSec,
			&item.P50InitialVersionSec, &item.P95InitialVersionSec,
			&item.P50NodePoolReadySec, &item.P95NodePoolReadySec,
		); err != nil {
			return nil, err
		}
		out.PlatformSummary = append(out.PlatformSummary, item)
	}

	// Selected-milestone percentiles: the dashboard header pins one milestone
	// (defaulting to InitialVersionRollout) so operators can compare the
	// headline stage across platforms under the active filter.
	selectedMilestone := filter.Milestone
	if selectedMilestone == "" || selectedMilestone == "all" {
		selectedMilestone = "InitialVersionRollout"
	}

	selectedScope := &sqlFilter{}
	runFilterSQL(selectedScope, trendFilterValues(filter), "r")
	clusterFilterSQL(selectedScope, trendFilterValues(filter), "ct")
	selectedScope.and("mt.milestone = ?", selectedMilestone)
	if filter.ExcludeFlapped {
		selectedScope.and("NOT mt.flapped_likely")
	}

	type selectedStats struct {
		samples int
		p50     *float64
		p95     *float64
	}
	selectedByPlatform := map[string]selectedStats{}

	selRows, err := s.pool.Query(ctx, `
		SELECT
			r.platform,
			COUNT(*),
			percentile_cont(0.50) WITHIN GROUP (ORDER BY mt.duration_seconds),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY mt.duration_seconds)
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = ct.build_id`+selectedScope.where()+`
		GROUP BY r.platform
	`, selectedScope.args...)
	if err != nil {
		return nil, fmt.Errorf("query selected milestone summary: %w", err)
	}
	defer selRows.Close()
	for selRows.Next() {
		var platform string
		var st selectedStats
		if err := selRows.Scan(&platform, &st.samples, &st.p50, &st.p95); err != nil {
			return nil, err
		}
		selectedByPlatform[platform] = st
	}
	if err := selRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate selected milestone summary: %w", err)
	}

	for i := range out.PlatformSummary {
		item := &out.PlatformSummary[i]
		item.SelectedMilestone = selectedMilestone
		if st, ok := selectedByPlatform[item.Platform]; ok {
			item.SelectedSamples = st.samples
			item.P50SelectedSec = st.p50
			item.P95SelectedSec = st.p95
		}
	}

	jobRows, err := s.pool.Query(ctx,
		`SELECT DISTINCT r.job_name FROM prow_runs r`+scope.where()+` ORDER BY r.job_name`,
		scope.args...)
	if err == nil {
		defer jobRows.Close()
		for jobRows.Next() {
			var j string
			if err := jobRows.Scan(&j); err == nil {
				out.AvailableJobs = append(out.AvailableJobs, j)
			}
		}
	}

	relRows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ct.release_version
		FROM cluster_timings ct
		JOIN prow_runs r ON r.build_id = ct.build_id`+scope.where()+`
			AND COALESCE(ct.release_version, '') <> ''
		ORDER BY ct.release_version
	`, scope.args...)
	if err == nil {
		defer relRows.Close()
		for relRows.Next() {
			var v string
			if err := relRows.Scan(&v); err == nil {
				out.AvailableReleaseVersions = append(out.AvailableReleaseVersions, v)
			}
		}
		// Cluster timings keep full CI tags; the dropdown wants stable
		// release streams so every run of 5.2.x shares one option.
		out.AvailableReleaseVersions = normalizeReleaseVersions(out.AvailableReleaseVersions)
	}

	varRows, err := s.pool.Query(ctx, `
		SELECT ct.platform, ct.variant, COUNT(*)
		FROM cluster_timings ct
		JOIN prow_runs r ON r.build_id = ct.build_id`+scope.where()+`
		GROUP BY ct.platform, ct.variant
		ORDER BY ct.platform, COUNT(*) DESC, ct.variant
	`, scope.args...)
	if err == nil {
		defer varRows.Close()
		for varRows.Next() {
			var v VariantOption
			if err := varRows.Scan(&v.Platform, &v.Variant, &v.Count); err == nil {
				out.AvailableVariant = append(out.AvailableVariant, v)
			}
		}
	}

	mileScope := scope.clone()
	mileScope.and("NOT mt.flapped_likely")
	mileRows, err := s.pool.Query(ctx, `
		SELECT mt.resource_kind, mt.milestone, mt.prom_metric_name, COUNT(*)
		FROM milestone_timings mt
		JOIN prow_runs r ON r.build_id = mt.build_id`+mileScope.where()+`
		GROUP BY mt.resource_kind, mt.milestone, mt.prom_metric_name
		ORDER BY mt.resource_kind, COUNT(*) DESC, mt.milestone
	`, mileScope.args...)
	if err == nil {
		defer mileRows.Close()
		for mileRows.Next() {
			var m MilestoneOption
			if err := mileRows.Scan(&m.ResourceKind, &m.Milestone, &m.PromMetricName, &m.Count); err == nil {
				out.AvailableMiles = append(out.AvailableMiles, m)
			}
		}
	}

	return out, nil
}

// Shared filter helpers. Every dashboard query applies the same predicates for
// days/platform/job/release/success plus the level-specific variant, milestone
// and flapped filters, so "the last 7 days on aws" means the same thing on
// every endpoint. Aliases are passed in because each query joins the same
// three tables under its own local names.

// filterValues is the filter subset shared by TrendFilter and RunFilter so one
// set of predicate builders serves both.
type filterValues struct {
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

func trendFilterValues(filter TrendFilter) filterValues {
	// The two structs share an identical field set, so a conversion keeps them
	// in lockstep: adding a filter to TrendFilter cannot silently drop it here.
	return filterValues(filter)
}

func runFilterValues(filter RunFilter) filterValues {
	return filterValues{
		Platform:       filter.Platform,
		JobType:        filter.JobType,
		Branch:         filter.Branch,
		JobName:        filter.JobName,
		Variant:        filter.Variant,
		ReleaseVersion: filter.ReleaseVersion,
		Days:           filter.Days,
		ExcludeFlapped: filter.ExcludeFlapped,
		OnlySuccess:    filter.OnlySuccess,
	}
}

// runFilterSQL appends the run-level predicates shared by every query.
func runFilterSQL(f *sqlFilter, filter filterValues, runAlias string) {
	days := filter.Days
	if days <= 0 {
		days = 30
	}
	f.and(runAlias+".started_at >= NOW() - make_interval(days => ?)", days)
	if filter.Platform != "" && filter.Platform != "all" {
		f.and(runAlias+".platform = ?", filter.Platform)
	}
	if filter.JobName != "" && filter.JobName != "all" {
		f.and(runAlias+".job_name = ?", filter.JobName)
	}
	jobTypeBranchFilterSQL(f, filter, runAlias)
	runReleaseFilterSQL(f, filter, runAlias)
	if filter.OnlySuccess {
		f.and(runAlias + ".result = 'SUCCESS'")
	}
}

// jobTypeBranchFilterSQL scopes runs to a dashboard stream: presubmit/main for
// the presubmit view, periodic/release-<minor> for a periodic view.
func jobTypeBranchFilterSQL(f *sqlFilter, filter filterValues, runAlias string) {
	if filter.JobType != "" && filter.JobType != "all" {
		f.and(runAlias+".job_type = ?", filter.JobType)
	}
	if filter.Branch != "" && filter.Branch != "all" {
		f.and(runAlias+".branch = ?", filter.Branch)
	}
}

// runVariantFilterSQL limits runs to those that provisioned the selected
// variant. Run-level queries use this instead of filtering a joined
// cluster_timings column so a run with several variants is not dropped.
func runVariantFilterSQL(f *sqlFilter, filter filterValues, runAlias string) {
	if filter.Variant != "" && filter.Variant != "all" {
		f.and("EXISTS (SELECT 1 FROM cluster_timings cvar WHERE cvar.build_id = "+runAlias+
			".build_id AND cvar.variant = ?)", filter.Variant)
	}
}

// runReleaseFilterSQL limits runs to those that provisioned the selected
// release version.
func runReleaseFilterSQL(f *sqlFilter, filter filterValues, runAlias string) {
	if cond, args := releaseVersionSQL("crv.release_version", filter.ReleaseVersion); cond != "" {
		f.and("EXISTS (SELECT 1 FROM cluster_timings crv WHERE crv.build_id = "+runAlias+
			".build_id AND "+cond+")", args...)
	}
}

// clusterFilterSQL appends cluster_timings-level predicates for clusterAlias.
func clusterFilterSQL(f *sqlFilter, filter filterValues, clusterAlias string) {
	if filter.Variant != "" && filter.Variant != "all" {
		f.and(clusterAlias+".variant = ?", filter.Variant)
	}
	appendReleaseVersionFilter(f, clusterAlias+".release_version", filter.ReleaseVersion)
}

// milestoneFilterSQL appends milestone_timings-level predicates for
// milestoneAlias.
func milestoneFilterSQL(f *sqlFilter, filter filterValues, milestoneAlias string) {
	if filter.Milestone != "" && filter.Milestone != "all" {
		f.and(milestoneAlias+".milestone = ?", filter.Milestone)
	}
	if filter.ExcludeFlapped {
		f.and(milestoneAlias + ".flapped_likely = FALSE")
	}
}

// podFilterSQL appends pod_timings-level predicates for podAlias.
func podFilterSQL(f *sqlFilter, filter filterValues, podAlias string) {
	if filter.Variant != "" && filter.Variant != "all" {
		f.and(podAlias+".variant = ?", filter.Variant)
	}
	if filter.ExcludeFlapped {
		f.and(podAlias + ".flapped = FALSE")
	}
}

// teardownFilterSQL appends teardown_timings-level predicates for
// teardownAlias. Teardowns measure cluster deletion duration and do not have a
// flap flag; ExcludeFlapped intentionally applies only to milestone and pod
// rows so post-rollout pod restarts never hide teardown measurements.
func teardownFilterSQL(f *sqlFilter, filter filterValues, teardownAlias string) {
	if filter.Variant != "" && filter.Variant != "all" {
		f.and(teardownAlias+".variant = ?", filter.Variant)
	}
}

// buildMilestoneFilterSQL builds the predicate set shared by the trend and
// breakdown queries, which join milestone_timings -> cluster_timings -> prow_runs.
func buildMilestoneFilterSQL(filter TrendFilter) *sqlFilter {
	v := trendFilterValues(filter)
	f := &sqlFilter{}
	runFilterSQL(f, v, "r")
	clusterFilterSQL(f, v, "ct")
	milestoneFilterSQL(f, v, "mt")
	return f
}

// trendPointLimit caps how many trend points a single request may return. A
// single selected milestone gets a much higher cap than "all milestones"
// because that is the series the dashboard actually plots.
func trendPointLimit(filter TrendFilter) int {
	if filter.Milestone != "" && filter.Milestone != "all" {
		return 10000
	}
	return 2000
}

// reverseTrendPoints flips a newest-first point slice into chronological order
// in place. Queries fetch newest-first so a LIMIT keeps the most recent data;
// charts need oldest-first.
func reverseTrendPoints(points []TrendPoint) {
	for i, j := 0, len(points)-1; i < j; i, j = i+1, j-1 {
		points[i], points[j] = points[j], points[i]
	}
}

func (s *PostgresStore) GetTrends(ctx context.Context, filter TrendFilter) ([]TrendPoint, []DailyBucket, error) {
	res, err := s.GetTrendsWithMeta(ctx, filter)
	if err != nil {
		return nil, nil, err
	}
	return res.Points, res.Daily, nil
}

// GetTrendsWithMeta returns the capped trend series plus the uncapped total so
// callers can tell the UI its series was truncated. Points are fetched
// newest-first so a LIMIT drops the OLDEST samples (not, as a naive ASC LIMIT
// did, the newest ones), then reversed into chronological order for the chart.
func (s *PostgresStore) GetTrendsWithMeta(ctx context.Context, filter TrendFilter) (*TrendsResult, error) {
	if filter.Milestone == "" {
		filter.Milestone = "InitialVersionRollout"
	}
	f := buildMilestoneFilterSQL(filter)

	var total int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id`+f.where(),
		f.args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("count trend points: %w", err)
	}

	limit := trendPointLimit(filter)
	pointQuery := fmt.Sprintf(`
		SELECT
			r.build_id, r.started_at, r.platform, r.job_name,
			ct.variant, ct.cluster_name, mt.milestone, mt.resource_kind,
			mt.duration_seconds, mt.flapped_likely, r.pr_number, r.result, r.spyglass_url
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id
		%s
		ORDER BY r.started_at DESC, r.build_id DESC
		LIMIT %d
	`, f.where(), limit)

	rows, err := s.pool.Query(ctx, pointQuery, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query trend points: %w", err)
	}
	defer rows.Close()

	points := []TrendPoint{}
	for rows.Next() {
		var p TrendPoint
		if err := rows.Scan(
			&p.BuildID, &p.StartedAt, &p.Platform, &p.JobName,
			&p.Variant, &p.ClusterName, &p.Milestone, &p.ResourceKind,
			&p.DurationSeconds, &p.FlappedLikely, &p.PRNumber, &p.Result, &p.SpyglassURL,
		); err != nil {
			return nil, err
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate trend points: %w", err)
	}
	reverseTrendPoints(points)

	buckets, err := s.queryDailyBuckets(ctx, filter, f)
	if err != nil {
		return nil, err
	}

	changes, err := s.queryBaseSHAChanges(ctx, filter, f)
	if err != nil {
		return nil, err
	}

	return &TrendsResult{
		Points:         points,
		Daily:          buckets,
		Total:          total,
		Truncated:      total > len(points),
		BaseSHAChanges: changes,
	}, nil
}

// queryDailyBuckets aggregates p25/p50/p75/p95 per UTC day and platform. The
// percentile and sample-count columns come from an unlimited aggregation, so
// the uncertainty band is never clipped by the trend point cap.
func (s *PostgresStore) queryDailyBuckets(ctx context.Context, filter TrendFilter, f *sqlFilter) ([]DailyBucket, error) {
	bRows, err := s.pool.Query(ctx, `
		SELECT
			to_char(date_trunc('day', r.started_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS day,
			r.platform,
			COUNT(*) AS samples,
			percentile_cont(0.25) WITHIN GROUP (ORDER BY mt.duration_seconds),
			percentile_cont(0.50) WITHIN GROUP (ORDER BY mt.duration_seconds),
			percentile_cont(0.75) WITHIN GROUP (ORDER BY mt.duration_seconds),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY mt.duration_seconds),
			AVG(mt.duration_seconds),
			MIN(mt.duration_seconds),
			MAX(mt.duration_seconds)
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id`+f.where()+`
		GROUP BY 1, 2
		ORDER BY 1 ASC, 2 ASC
	`, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query daily buckets: %w", err)
	}
	defer bRows.Close()

	buckets := []DailyBucket{}
	for bRows.Next() {
		var b DailyBucket
		if err := bRows.Scan(&b.Day, &b.Platform, &b.Samples, &b.P25Sec, &b.P50Sec, &b.P75Sec, &b.P95Sec, &b.MeanSec, &b.MinSec, &b.MaxSec); err != nil {
			return nil, err
		}
		buckets = append(buckets, b)
	}
	if err := bRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate daily buckets: %w", err)
	}

	// Distinct SHAs per day in first-appearance order, merged into the buckets
	// so the chart can mark the day the tested commit changed.
	shaRows, err := s.pool.Query(ctx, `
		SELECT day, platform, array_agg(base_sha ORDER BY first_seen)
		FROM (
			SELECT
				to_char(date_trunc('day', r.started_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS day,
				r.platform,
				r.base_sha,
				MIN(r.started_at) AS first_seen
			FROM milestone_timings mt
			JOIN cluster_timings ct ON ct.id = mt.cluster_id
			JOIN prow_runs r ON r.build_id = mt.build_id`+f.where()+`
				AND COALESCE(r.base_sha, '') <> ''
			GROUP BY 1, 2, 3
		) seen
		GROUP BY 1, 2
	`, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query daily base shas: %w", err)
	}
	defer shaRows.Close()

	type dayKey struct{ day, platform string }
	shas := map[dayKey][]string{}
	for shaRows.Next() {
		var k dayKey
		var list []string
		if err := shaRows.Scan(&k.day, &k.platform, &list); err != nil {
			return nil, err
		}
		shas[k] = list
	}
	if err := shaRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate daily base shas: %w", err)
	}
	for i := range buckets {
		if list, ok := shas[dayKey{day: buckets[i].Day, platform: buckets[i].Platform}]; ok {
			buckets[i].BaseSHAs = list
		}
	}

	return buckets, nil
}

// queryBaseSHAChanges finds the first run observed for each distinct base SHA
// so the chart can draw commit-change markers across the whole window.
func (s *PostgresStore) queryBaseSHAChanges(ctx context.Context, filter TrendFilter, f *sqlFilter) ([]BaseSHAChange, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT
			r.base_sha,
			MIN(r.started_at) AS first_seen,
			(array_agg(r.build_id ORDER BY r.started_at ASC, r.build_id ASC))[1] AS build_id
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id`+f.where()+`
			AND COALESCE(r.base_sha, '') <> ''
		GROUP BY r.base_sha
		ORDER BY first_seen ASC
	`, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query base sha changes: %w", err)
	}
	defer rows.Close()

	changes := []BaseSHAChange{}
	for rows.Next() {
		var c BaseSHAChange
		if err := rows.Scan(&c.BaseSHA, &c.StartedAt, &c.BuildID); err != nil {
			return nil, err
		}
		changes = append(changes, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate base sha changes: %w", err)
	}
	return changes, nil
}

func (s *PostgresStore) GetBreakdown(ctx context.Context, filter TrendFilter) ([]MilestoneBreakdown, error) {
	filter.Milestone = ""
	f := buildMilestoneFilterSQL(filter)

	q := fmt.Sprintf(`
		SELECT
			mt.resource_kind,
			mt.milestone,
			mt.prom_metric_name,
			r.platform,
			COUNT(*) AS samples,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY mt.duration_seconds) AS p50,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY mt.duration_seconds) AS p95,
			AVG(mt.duration_seconds) AS mean
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id
		%s
		GROUP BY mt.resource_kind, mt.milestone, mt.prom_metric_name, r.platform
		ORDER BY r.platform, p50 ASC
	`, f.where())

	rows, err := s.pool.Query(ctx, q, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query breakdown: %w", err)
	}
	defer rows.Close()

	out := []MilestoneBreakdown{}
	for rows.Next() {
		var b MilestoneBreakdown
		if err := rows.Scan(&b.ResourceKind, &b.Milestone, &b.PromMetricName, &b.Platform, &b.Samples, &b.P50Sec, &b.P95Sec, &b.MeanSec); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

const runSelectCols = `
	build_id, job_name, job_type, platform, branch,
	pr_number, pr_author, pr_title, base_sha, head_sha,
	result, started_at, COALESCE(duration_seconds, 0), spyglass_url, gcs_prefix,
	cluster_count, scraped_at`

func scanRunRecord(row pgx.Row) (RunRecord, error) {
	var r RunRecord
	err := row.Scan(
		&r.BuildID, &r.JobName, &r.JobType, &r.Platform, &r.Branch,
		&r.PRNumber, &r.PRAuthor, &r.PRTitle, &r.BaseSHA, &r.HeadSHA,
		&r.Result, &r.StartedAt, &r.DurationSeconds, &r.SpyglassURL, &r.GCSPrefix,
		&r.ClusterCount, &r.ScrapedAt,
	)
	return r, err
}

// buildRunFilterWhere builds the WHERE predicates shared by ListRuns' COUNT and
// page queries so both always agree on which runs match the filter.
func buildRunFilterWhere(filter RunFilter) *sqlFilter {
	v := runFilterValues(filter)
	f := &sqlFilter{}
	if filter.Days > 0 {
		f.and("r.started_at >= NOW() - make_interval(days => ?)", filter.Days)
	}
	if filter.Platform != "" && filter.Platform != "all" {
		f.and("r.platform = ?", filter.Platform)
	}
	if filter.JobName != "" && filter.JobName != "all" {
		f.and("r.job_name = ?", filter.JobName)
	}
	jobTypeBranchFilterSQL(f, v, "r")
	runVariantFilterSQL(f, v, "r")
	runReleaseFilterSQL(f, v, "r")
	if filter.OnlySuccess {
		f.and("r.result = 'SUCCESS'")
	}
	return f
}

// ListRuns returns one page of runs matching filter plus the total number of
// matching rows, ignoring limit and offset. A separate COUNT query (rather
// than COUNT(*) OVER()) keeps the total accurate even when offset is past the
// last row, where the page query returns no rows at all.
func (s *PostgresStore) ListRuns(ctx context.Context, filter RunFilter) ([]RunRecord, int, error) {
	limit, offset := NormalizeRunPagination(filter.Limit, filter.Offset)
	f := buildRunFilterWhere(filter)

	var total int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM prow_runs r`+f.where(), f.args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count runs: %w", err)
	}

	// build_id breaks started_at ties so OFFSET paging is stable across pages
	// when several runs share a timestamp.
	args := append(f.args, limit, offset)
	rows, err := s.pool.Query(ctx,
		`SELECT `+runSelectCols+` FROM prow_runs r`+f.where()+fmt.Sprintf(
			` ORDER BY r.started_at DESC, r.build_id DESC LIMIT $%d OFFSET $%d`, len(f.args)+1, len(f.args)+2),
		args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	runs := []RunRecord{}
	for rows.Next() {
		r, err := scanRunRecord(rows)
		if err != nil {
			return nil, 0, err
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return runs, total, nil
}

func (s *PostgresStore) GetRunDetail(ctx context.Context, buildID string) (*RunDetail, error) {
	run, err := scanRunRecord(s.pool.QueryRow(ctx,
		`SELECT `+runSelectCols+` FROM prow_runs WHERE build_id = $1`, buildID))
	if err != nil {
		return nil, err
	}

	cRows, err := s.pool.Query(ctx, `
		SELECT id, variant, cluster_name, platform, COALESCE(topology, ''), COALESCE(release_version, ''),
		       creation_time, control_plane_ready_sec, initial_version_ready_sec, nodepool_ready_sec
		FROM cluster_timings
		WHERE build_id = $1
		ORDER BY variant, cluster_name
	`, buildID)
	if err != nil {
		return nil, err
	}
	defer cRows.Close()

	type clusterRow struct {
		id int64
		ct parser.ClusterTiming
	}
	var cList []clusterRow
	indexByID := make(map[int64]int)
	for cRows.Next() {
		var cr clusterRow
		if err := cRows.Scan(
			&cr.id, &cr.ct.Variant, &cr.ct.ClusterName, &cr.ct.Platform, &cr.ct.Topology, &cr.ct.ReleaseVersion,
			&cr.ct.CreationTime, &cr.ct.ControlPlaneReadySec, &cr.ct.InitialVersionReadySec, &cr.ct.NodePoolReadySec,
		); err != nil {
			return nil, err
		}
		indexByID[cr.id] = len(cList)
		cList = append(cList, cr)
	}

	mRows, err := s.pool.Query(ctx, `
		SELECT cluster_id, resource_kind, resource_name, milestone, prom_metric_name,
		       status, transition_time, duration_seconds, flapped_likely
		FROM milestone_timings
		WHERE build_id = $1
		ORDER BY duration_seconds ASC
	`, buildID)
	if err != nil {
		return nil, err
	}
	defer mRows.Close()

	for mRows.Next() {
		var clusterID int64
		var m parser.ConditionMilestone
		if err := mRows.Scan(
			&clusterID, &m.ResourceKind, &m.ResourceName, &m.Milestone, &m.PromMetricName,
			&m.Status, &m.TransitionTime, &m.DurationSeconds, &m.FlappedLikely,
		); err != nil {
			return nil, err
		}
		if idx, ok := indexByID[clusterID]; ok {
			cList[idx].ct.Milestones = append(cList[idx].ct.Milestones, m)
		}
	}

	clusters := make([]parser.ClusterTiming, 0, len(cList))
	for _, cr := range cList {
		clusters = append(clusters, cr.ct)
	}

	return &RunDetail{
		Run:      run,
		Clusters: clusters,
	}, nil
}

func (s *PostgresStore) ListOpenMetricsSamples(ctx context.Context, days int, excludeFlapped, onlySuccess bool) ([]OpenMetricsSample, error) {
	if days <= 0 {
		days = 14
	}
	since := time.Now().UTC().AddDate(0, 0, -days)
	extra := ""
	if excludeFlapped {
		extra += " AND mt.flapped_likely = FALSE"
	}
	if onlySuccess {
		extra += " AND r.result = 'SUCCESS'"
	}

	q := fmt.Sprintf(`
		SELECT
			mt.prom_metric_name, r.platform, r.job_name, ct.variant,
			mt.resource_kind, mt.milestone, r.build_id, ct.cluster_name,
			mt.duration_seconds, mt.transition_time
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id
		WHERE r.started_at >= $1 %s
		ORDER BY mt.transition_time DESC, mt.id DESC
		LIMIT 25000
	`, extra)

	rows, err := s.pool.Query(ctx, q, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	samples := []OpenMetricsSample{}
	for rows.Next() {
		var sm OpenMetricsSample
		if err := rows.Scan(
			&sm.PromMetricName, &sm.Platform, &sm.JobName, &sm.Variant,
			&sm.ResourceKind, &sm.Milestone, &sm.BuildID, &sm.ClusterName,
			&sm.DurationSeconds, &sm.TransitionTime,
		); err != nil {
			return nil, err
		}
		samples = append(samples, sm)
	}
	return samples, nil
}

// buildPodFilterSQL is the predicate set shared by the pod breakdown query.
func buildPodFilterSQL(filter TrendFilter) *sqlFilter {
	v := trendFilterValues(filter)
	f := &sqlFilter{}
	runFilterSQL(f, v, "r")
	podFilterSQL(f, v, "p")
	return f
}

// buildTeardownFilterSQL is the predicate set shared by the teardown queries.
func buildTeardownFilterSQL(filter TrendFilter) *sqlFilter {
	v := trendFilterValues(filter)
	f := &sqlFilter{}
	runFilterSQL(f, v, "r")
	teardownFilterSQL(f, v, "t")
	return f
}

func (s *PostgresStore) SavePodTimings(ctx context.Context, buildID, platform, variant, clusterName string, pods []parser.PodTiming) error {
	if len(pods) == 0 {
		return nil
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin pod timings tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, p := range pods {
		_, err := tx.Exec(ctx, `
			INSERT INTO pod_timings (
				build_id, platform, variant, cluster_name, component, pod_name,
				creation_time, scheduled_sec, initialized_sec, ready_sec,
				since_cluster_creation_sec, restart_count, flapped, restart_reason
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT (build_id, cluster_name, pod_name) DO UPDATE SET
				scheduled_sec = EXCLUDED.scheduled_sec,
				initialized_sec = EXCLUDED.initialized_sec,
				ready_sec = EXCLUDED.ready_sec,
				since_cluster_creation_sec = EXCLUDED.since_cluster_creation_sec,
				restart_count = EXCLUDED.restart_count,
				flapped = EXCLUDED.flapped,
				restart_reason = EXCLUDED.restart_reason
		`,
			buildID, platform, variant, clusterName, p.Component, p.PodName,
			p.CreationTime, p.ScheduledSec, p.InitializedSec, p.ReadySec,
			p.SinceClusterCreationSec, p.RestartCount, p.Flapped, p.RestartReason,
		)
		if err != nil {
			return fmt.Errorf("upsert pod timing %s/%s: %w", clusterName, p.PodName, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit pod timings tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetPodBreakdown(ctx context.Context, filter TrendFilter) ([]PodBreakdownItem, error) {
	f := buildPodFilterSQL(filter)

	q := fmt.Sprintf(`
		SELECT
			p.platform,
			p.component,
			COUNT(*) AS samples,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY p.ready_sec)
				FILTER (WHERE p.ready_sec IS NOT NULL) AS p50_ready_sec,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY p.ready_sec)
				FILTER (WHERE p.ready_sec IS NOT NULL) AS p95_ready_sec,
			AVG(p.ready_sec) AS mean_ready_sec,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY p.since_cluster_creation_sec)
				FILTER (WHERE p.since_cluster_creation_sec IS NOT NULL) AS p50_since_creation_sec,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY p.since_cluster_creation_sec)
				FILTER (WHERE p.since_cluster_creation_sec IS NOT NULL) AS p95_since_creation_sec,
			AVG(p.restart_count)::double precision AS avg_restarts,
			(COUNT(*) FILTER (WHERE p.restart_count > 0))::double precision * 100.0 / COUNT(*) AS restart_rate_pct,
			COALESCE(mode() WITHIN GROUP (ORDER BY p.restart_reason)
				FILTER (WHERE p.restart_reason <> ''), '') AS top_restart_reason
		FROM pod_timings p
		JOIN prow_runs r ON r.build_id = p.build_id
		%s
		GROUP BY p.platform, p.component
		ORDER BY p50_since_creation_sec DESC NULLS LAST, p.component ASC
	`, f.where())

	rows, err := s.pool.Query(ctx, q, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query pod breakdown: %w", err)
	}
	defer rows.Close()

	out := []PodBreakdownItem{}
	for rows.Next() {
		var item PodBreakdownItem
		if err := rows.Scan(
			&item.Platform, &item.Component, &item.Samples,
			&item.P50ReadySec, &item.P95ReadySec, &item.MeanReadySec,
			&item.P50SinceCreationSec, &item.P95SinceCreationSec,
			&item.AvgRestarts, &item.RestartRatePct, &item.TopRestartReason,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func (s *PostgresStore) SaveTeardownTimings(ctx context.Context, buildID string, teardowns []parser.TeardownTiming) error {
	if len(teardowns) == 0 {
		return nil
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin teardown timings tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, t := range teardowns {
		_, err := tx.Exec(ctx, `
			INSERT INTO teardown_timings (
				build_id, platform, variant, cluster_name, started_at,
				hc_destroy_sec, infra_destroy_sec, total_destroy_sec, succeeded
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (build_id, cluster_name) DO UPDATE SET
				platform = EXCLUDED.platform,
				variant = EXCLUDED.variant,
				started_at = EXCLUDED.started_at,
				hc_destroy_sec = EXCLUDED.hc_destroy_sec,
				infra_destroy_sec = EXCLUDED.infra_destroy_sec,
				total_destroy_sec = EXCLUDED.total_destroy_sec,
				succeeded = EXCLUDED.succeeded
		`,
			buildID, t.Platform, t.Variant, t.ClusterName, t.StartedAt,
			t.HCDestroySec, t.InfraDestroySec, t.TotalDestroySec, t.Succeeded,
		)
		if err != nil {
			return fmt.Errorf("upsert teardown timing %s/%s: %w", buildID, t.ClusterName, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit teardown timings tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetTeardownStats(ctx context.Context, filter TrendFilter) ([]TeardownStatsItem, []TeardownPoint, error) {
	f := buildTeardownFilterSQL(filter)

	statsQuery := fmt.Sprintf(`
		SELECT
			t.platform,
			t.variant,
			COUNT(*) AS samples,
			COUNT(*) FILTER (WHERE t.succeeded) AS succeeded_count,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY t.hc_destroy_sec)
				FILTER (WHERE t.hc_destroy_sec IS NOT NULL) AS p50_hc_destroy_sec,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY t.hc_destroy_sec)
				FILTER (WHERE t.hc_destroy_sec IS NOT NULL) AS p95_hc_destroy_sec,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY t.infra_destroy_sec)
				FILTER (WHERE t.infra_destroy_sec IS NOT NULL) AS p50_infra_destroy_sec,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY t.infra_destroy_sec)
				FILTER (WHERE t.infra_destroy_sec IS NOT NULL) AS p95_infra_destroy_sec,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY t.total_destroy_sec)
				FILTER (WHERE t.total_destroy_sec IS NOT NULL) AS p50_total_destroy_sec,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY t.total_destroy_sec)
				FILTER (WHERE t.total_destroy_sec IS NOT NULL) AS p95_total_destroy_sec
		FROM teardown_timings t
		JOIN prow_runs r ON r.build_id = t.build_id
		%s
		GROUP BY t.platform, t.variant
		ORDER BY t.platform, t.variant
	`, f.where())

	rows, err := s.pool.Query(ctx, statsQuery, f.args...)
	if err != nil {
		return nil, nil, fmt.Errorf("query teardown stats: %w", err)
	}
	defer rows.Close()

	stats := []TeardownStatsItem{}
	for rows.Next() {
		var item TeardownStatsItem
		if err := rows.Scan(
			&item.Platform, &item.Variant, &item.Samples, &item.SucceededCount,
			&item.P50HCDestroySec, &item.P95HCDestroySec,
			&item.P50InfraDestroySec, &item.P95InfraDestroySec,
			&item.P50TotalDestroySec, &item.P95TotalDestroySec,
		); err != nil {
			return nil, nil, err
		}
		stats = append(stats, item)
	}

	pointQuery := fmt.Sprintf(`
		SELECT
			t.build_id, t.started_at, t.platform, t.variant, t.cluster_name,
			t.hc_destroy_sec, t.infra_destroy_sec, t.total_destroy_sec,
			t.succeeded, r.pr_number, r.spyglass_url
		FROM teardown_timings t
		JOIN prow_runs r ON r.build_id = t.build_id
		%s
		ORDER BY t.started_at ASC, t.cluster_name ASC
	`, f.where())

	pRows, err := s.pool.Query(ctx, pointQuery, f.args...)
	if err != nil {
		return nil, nil, fmt.Errorf("query teardown points: %w", err)
	}
	defer pRows.Close()

	points := []TeardownPoint{}
	for pRows.Next() {
		var p TeardownPoint
		if err := pRows.Scan(
			&p.BuildID, &p.StartedAt, &p.Platform, &p.Variant, &p.ClusterName,
			&p.HCDestroySec, &p.InfraDestroySec, &p.TotalDestroySec,
			&p.Succeeded, &p.PRNumber, &p.SpyglassURL,
		); err != nil {
			return nil, nil, err
		}
		points = append(points, p)
	}

	return stats, points, nil
}

func (s *PostgresStore) GetPRSamples(ctx context.Context, prNumber int, onlySuccess, excludeFlapped bool) ([]prreport.Sample, error) {
	clauses := []string{"r.pr_number = $1"}
	args := []any{prNumber}
	if onlySuccess {
		clauses = append(clauses, "r.result = 'SUCCESS'")
	}
	if excludeFlapped {
		clauses = append(clauses, "NOT m.flapped_likely")
	}

	q := fmt.Sprintf(`
		SELECT
			r.platform, r.job_name, r.build_id, r.spyglass_url,
			ct.variant, m.milestone, m.duration_seconds
		FROM milestone_timings m
		JOIN cluster_timings ct ON ct.id = m.cluster_id
		JOIN prow_runs r ON r.build_id = m.build_id
		WHERE %s
		ORDER BY r.started_at ASC, r.build_id ASC
	`, strings.Join(clauses, " AND "))

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query pr samples: %w", err)
	}
	defer rows.Close()

	samples := []prreport.Sample{}
	for rows.Next() {
		var sample prreport.Sample
		if err := rows.Scan(
			&sample.Platform, &sample.JobName, &sample.BuildID, &sample.SpyglassURL,
			&sample.Variant, &sample.Milestone, &sample.DurationSec,
		); err != nil {
			return nil, err
		}
		samples = append(samples, sample)
	}
	return samples, nil
}

func (s *PostgresStore) GetBaselineStats(ctx context.Context, days int, excludePR int, onlySuccess, excludeFlapped bool) ([]prreport.Baseline, error) {
	if days <= 0 {
		days = 30
	}

	// PR-versus-main comparisons are only meaningful against main presubmits;
	// periodic runs on release-* branches would pollute the baseline.
	clauses := []string{
		"r.started_at >= NOW() - make_interval(days => $1)",
		"r.job_type = 'presubmit'",
		"r.branch = 'main'",
	}
	args := []any{days}
	argIdx := 2
	if excludePR > 0 {
		clauses = append(clauses, fmt.Sprintf("(r.pr_number IS NULL OR r.pr_number <> $%d)", argIdx))
		args = append(args, excludePR)
	}
	if onlySuccess {
		clauses = append(clauses, "r.result = 'SUCCESS'")
	}
	if excludeFlapped {
		clauses = append(clauses, "NOT m.flapped_likely")
	}

	q := fmt.Sprintf(`
		SELECT
			r.platform,
			ct.variant,
			m.milestone,
			COUNT(*) AS samples,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY m.duration_seconds) AS p50_sec,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY m.duration_seconds) AS p95_sec
		FROM milestone_timings m
		JOIN cluster_timings ct ON ct.id = m.cluster_id
		JOIN prow_runs r ON r.build_id = m.build_id
		WHERE %s
		GROUP BY r.platform, ct.variant, m.milestone
		ORDER BY r.platform, ct.variant, m.milestone
	`, strings.Join(clauses, " AND "))

	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query baseline stats: %w", err)
	}
	defer rows.Close()

	baselines := []prreport.Baseline{}
	for rows.Next() {
		var b prreport.Baseline
		if err := rows.Scan(&b.Platform, &b.Variant, &b.Milestone, &b.Samples, &b.P50Sec, &b.P95Sec); err != nil {
			return nil, err
		}
		baselines = append(baselines, b)
	}
	return baselines, nil
}

// DefaultSlowModeThresholdSec is the 25-minute cutoff used when a caller does
// not pass an explicit slow-mode threshold.
const DefaultSlowModeThresholdSec = 1500.0

// Slow-mode histogram bucket width, in seconds.
const slowModeHistogramBucketSec = 200.0

// worstSlowRunsLimit caps the worst-runs list returned by GetSlowModeStats.
const worstSlowRunsLimit = 20

// GetHealthStatus reports whether the data pipeline is alive: the database
// answers a ping, the scraper wrote recently, and the newest scraped run is
// not stale.
func (s *PostgresStore) GetHealthStatus(ctx context.Context) (*HealthStatus, error) {
	if err := s.pool.Ping(ctx); err != nil {
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	out := &HealthStatus{Healthy: true}
	if err := s.pool.QueryRow(ctx,
		`SELECT
			GREATEST(
				(SELECT MAX(scraped_at) FROM prow_runs),
				(SELECT last_scraped_at FROM scraper_heartbeat WHERE id = 1)
			),
			(SELECT MAX(started_at) FROM prow_runs),
			(SELECT COUNT(*) FROM prow_runs)`,
	).Scan(&out.LastScrapedAt, &out.NewestRunStartedAt, &out.TotalRuns); err != nil {
		return nil, fmt.Errorf("query pipeline health: %w", err)
	}
	now := time.Now().UTC()
	if out.LastScrapedAt != nil {
		lag := now.Sub(*out.LastScrapedAt).Seconds()
		out.ScrapeLagSeconds = &lag
	}
	if out.NewestRunStartedAt != nil {
		age := now.Sub(*out.NewestRunStartedAt).Seconds()
		out.DataAgeSeconds = &age
	}
	return out, nil
}

// percentOrZero returns num/den as a percentage, or 0 when the denominator is
// empty (an empty window has no meaningful rate).
func percentOrZero(num, den int) float64 {
	if den <= 0 {
		return 0
	}
	return float64(num) / float64(den) * 100
}

// computeRates fills the pass-rate percentages from the outcome counts.
func (i *PassRateItem) computeRates() {
	i.PassRatePct = percentOrZero(i.Success, i.Total)
	i.PassRateExclAbortedPct = percentOrZero(i.Success, i.Total-i.Aborted)
}

// outcomeClassSQL classifies a run exactly like v_run_outcomes. Keeping the
// CASE in one place (here) means the Go and Grafana numbers cannot drift.
const outcomeClassSQL = `
	CASE
		WHEN r.result = 'SUCCESS' THEN 'success'
		WHEN r.cluster_count = 0 OR COALESCE(r.duration_seconds, 0) < 60 THEN 'no_clusters'
		WHEN r.result = 'ABORTED' THEN 'aborted'
		ELSE 'failure'
	END`

// GetPassRateStats computes success/failure/aborted/no-cluster counts overall,
// per platform and per day. It always evaluates every result (OnlySuccess is
// ignored) because a pass rate that only counts successes is meaningless.
func (s *PostgresStore) GetPassRateStats(ctx context.Context, filter TrendFilter) (*PassRateStats, error) {
	filter.OnlySuccess = false
	filter.Milestone = ""
	v := trendFilterValues(filter)
	f := &sqlFilter{}
	runFilterSQL(f, v, "r")
	runVariantFilterSQL(f, v, "r")

	q := `
		WITH classified AS (
			SELECT
				r.platform,
				to_char(date_trunc('day', r.started_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS day,
				` + outcomeClassSQL + ` AS outcome_class
			FROM prow_runs r` + f.where() + `
		)
		SELECT
			platform,
			COALESCE(day, '') AS day,
			COUNT(*) AS total,
			COUNT(*) FILTER (WHERE outcome_class = 'success') AS success,
			COUNT(*) FILTER (WHERE outcome_class = 'failure') AS failure,
			COUNT(*) FILTER (WHERE outcome_class = 'aborted') AS aborted,
			COUNT(*) FILTER (WHERE outcome_class = 'no_clusters') AS no_clusters
		FROM classified
		GROUP BY GROUPING SETS ((platform), (platform, day))
		ORDER BY 1 ASC, 2 ASC`

	rows, err := s.pool.Query(ctx, q, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query pass rate stats: %w", err)
	}
	defer rows.Close()

	out := &PassRateStats{Platforms: []PassRateItem{}, Daily: []PassRateDayItem{}}
	for rows.Next() {
		var platform, day string
		var item PassRateItem
		if err := rows.Scan(&platform, &day, &item.Total, &item.Success, &item.Failure, &item.Aborted, &item.NoClusters); err != nil {
			return nil, err
		}
		item.computeRates()
		if day == "" {
			item.Platform = platform
			out.Platforms = append(out.Platforms, item)
			out.Total += item.Total
			out.Success += item.Success
			out.Failure += item.Failure
			out.Aborted += item.Aborted
			out.NoClusters += item.NoClusters
			continue
		}
		out.Daily = append(out.Daily, PassRateDayItem{Day: day, Platform: platform, PassRateItem: item})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pass rate stats: %w", err)
	}
	out.computeRates()
	return out, nil
}

// GetSlowModeStats reports how often the selected milestone exceeds the slow
// threshold, with per-platform summary, a fixed-width histogram and the worst
// offending runs.
func (s *PostgresStore) GetSlowModeStats(ctx context.Context, filter TrendFilter, thresholdSec float64) (*SlowModeStats, error) {
	if thresholdSec <= 0 {
		thresholdSec = DefaultSlowModeThresholdSec
	}
	if filter.Milestone == "" {
		filter.Milestone = "InitialVersionRollout"
	}
	f := buildMilestoneFilterSQL(filter)
	thresholdArg := fmt.Sprintf("$%d", len(f.args)+1)
	args := append(append([]any{}, f.args...), thresholdSec)

	out := &SlowModeStats{
		Milestone:    filter.Milestone,
		ThresholdSec: thresholdSec,
		Platforms:    []SlowModeSummary{},
		Histogram:    []SlowModeBucket{},
		WorstRuns:    []SlowModeRun{},
	}

	summaryRows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT
			r.platform,
			COUNT(*) AS total,
			COUNT(*) FILTER (WHERE mt.duration_seconds > %s) AS slow_count,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY mt.duration_seconds),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY mt.duration_seconds)
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id%s
		GROUP BY r.platform
		ORDER BY r.platform
	`, thresholdArg, f.where()), args...)
	if err != nil {
		return nil, fmt.Errorf("query slow mode summary: %w", err)
	}
	for summaryRows.Next() {
		var item SlowModeSummary
		if err := summaryRows.Scan(&item.Platform, &item.Total, &item.SlowCount, &item.P50Sec, &item.P95Sec); err != nil {
			summaryRows.Close()
			return nil, err
		}
		item.SlowPct = percentOrZero(item.SlowCount, item.Total)
		out.Platforms = append(out.Platforms, item)
	}
	if err := summaryRows.Err(); err != nil {
		summaryRows.Close()
		return nil, fmt.Errorf("iterate slow mode summary: %w", err)
	}
	summaryRows.Close()

	histRows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT
			r.platform,
			floor(mt.duration_seconds / %f) * %f AS bucket_start,
			COUNT(*)
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id%s
		GROUP BY 1, 2
		ORDER BY 1, 2
	`, slowModeHistogramBucketSec, slowModeHistogramBucketSec, f.where()), f.args...)
	if err != nil {
		return nil, fmt.Errorf("query slow mode histogram: %w", err)
	}
	for histRows.Next() {
		var b SlowModeBucket
		if err := histRows.Scan(&b.Platform, &b.BucketStartSec, &b.Count); err != nil {
			histRows.Close()
			return nil, err
		}
		b.BucketEndSec = b.BucketStartSec + slowModeHistogramBucketSec
		out.Histogram = append(out.Histogram, b)
	}
	if err := histRows.Err(); err != nil {
		histRows.Close()
		return nil, fmt.Errorf("iterate slow mode histogram: %w", err)
	}
	histRows.Close()

	worstRows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT
			r.build_id,
			MIN(r.started_at) AS started_at,
			r.platform,
			r.pr_number,
			COALESCE(r.base_sha, ''),
			COALESCE(MAX(ct.release_version), ''),
			COUNT(*) AS total_clusters,
			COUNT(*) FILTER (WHERE mt.duration_seconds > %s) AS slow_clusters,
			MAX(mt.duration_seconds) AS max_sec,
			r.spyglass_url
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id%s
		GROUP BY r.build_id, r.platform, r.pr_number, r.base_sha
		HAVING COUNT(*) FILTER (WHERE mt.duration_seconds > %s) > 0
		ORDER BY slow_clusters DESC, max_sec DESC, r.build_id ASC
		LIMIT %d
	`, thresholdArg, f.where(), thresholdArg, worstSlowRunsLimit), args...)
	if err != nil {
		return nil, fmt.Errorf("query slow mode worst runs: %w", err)
	}
	defer worstRows.Close()
	for worstRows.Next() {
		var r SlowModeRun
		if err := worstRows.Scan(
			&r.BuildID, &r.StartedAt, &r.Platform, &r.PRNumber, &r.BaseSHA,
			&r.ReleaseVersion, &r.TotalClusters, &r.SlowClusters, &r.MaxSec, &r.SpyglassURL,
		); err != nil {
			return nil, err
		}
		r.SlowPct = percentOrZero(r.SlowClusters, r.TotalClusters)
		out.WorstRuns = append(out.WorstRuns, r)
	}
	if err := worstRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate slow mode worst runs: %w", err)
	}

	return out, nil
}

// GetPhaseWaterfall aggregates per-cluster phase durations from the
// v_phase_durations view. Each duration is computed per cluster first and only
// then passed through percentile_cont, so a p50 phase duration is a real
// median rather than the (wrong) difference of two p50 milestones.
func (s *PostgresStore) GetPhaseWaterfall(ctx context.Context, filter TrendFilter) ([]PhaseWaterfallItem, error) {
	f := phaseWaterfallFilterSQL(filter)

	rows, err := s.pool.Query(ctx, `
		SELECT
			v.platform,
			v.phase_order,
			v.phase_name,
			v.plane,
			COUNT(*),
			percentile_cont(0.50) WITHIN GROUP (ORDER BY v.duration_seconds),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY v.duration_seconds),
			AVG(v.duration_seconds)
		FROM v_phase_durations v`+f.where()+`
		GROUP BY v.platform, v.phase_order, v.phase_name, v.plane
		ORDER BY v.platform, v.phase_order
	`, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query phase waterfall: %w", err)
	}
	defer rows.Close()

	out := []PhaseWaterfallItem{}
	for rows.Next() {
		var item PhaseWaterfallItem
		if err := rows.Scan(
			&item.Platform, &item.PhaseOrder, &item.PhaseName, &item.Plane,
			&item.Samples, &item.P50Sec, &item.P95Sec, &item.MeanSec,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate phase waterfall: %w", err)
	}
	return out, nil
}

// phaseWaterfallFilterSQL builds the predicates for GetPhaseWaterfall.
func phaseWaterfallFilterSQL(filter TrendFilter) *sqlFilter {
	days := filter.Days
	if days <= 0 {
		days = 30
	}
	f := &sqlFilter{}
	f.and("v.started_at >= NOW() - make_interval(days => ?)", days)
	if filter.Platform != "" && filter.Platform != "all" {
		f.and("v.platform = ?", filter.Platform)
	}
	if filter.JobName != "" && filter.JobName != "all" {
		f.and("v.job_name = ?", filter.JobName)
	}
	jobTypeBranchFilterSQL(f, trendFilterValues(filter), "v")
	if filter.Variant != "" && filter.Variant != "all" {
		f.and("v.variant = ?", filter.Variant)
	}
	appendReleaseVersionFilter(f, "v.release_version", filter.ReleaseVersion)
	if filter.OnlySuccess {
		f.and("v.result = 'SUCCESS'")
	}
	return f
}

// GetVariantStats groups the selected milestone by platform and variant with
// no LIMIT, so per-variant distributions are never clipped by the trend cap.
func (s *PostgresStore) GetVariantStats(ctx context.Context, filter TrendFilter) ([]VariantStatItem, error) {
	if filter.Milestone == "" {
		filter.Milestone = "InitialVersionRollout"
	}
	f := buildMilestoneFilterSQL(filter)

	rows, err := s.pool.Query(ctx, `
		SELECT
			r.platform,
			ct.variant,
			COUNT(*),
			percentile_cont(0.50) WITHIN GROUP (ORDER BY mt.duration_seconds),
			percentile_cont(0.95) WITHIN GROUP (ORDER BY mt.duration_seconds),
			MIN(mt.duration_seconds),
			MAX(mt.duration_seconds)
		FROM milestone_timings mt
		JOIN cluster_timings ct ON ct.id = mt.cluster_id
		JOIN prow_runs r ON r.build_id = mt.build_id`+f.where()+`
		GROUP BY r.platform, ct.variant
		ORDER BY r.platform, ct.variant
	`, f.args...)
	if err != nil {
		return nil, fmt.Errorf("query variant stats: %w", err)
	}
	defer rows.Close()

	out := []VariantStatItem{}
	for rows.Next() {
		var item VariantStatItem
		if err := rows.Scan(&item.Platform, &item.Variant, &item.Samples, &item.P50Sec, &item.P95Sec, &item.MinSec, &item.MaxSec); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate variant stats: %w", err)
	}
	return out, nil
}

// PoolStats snapshots the connection pool for Prometheus self-monitoring.
func (s *PostgresStore) PoolStats() PoolMetrics {
	return poolMetrics(s.pool.Stat())
}

// poolMetrics converts a pgxpool.Stat into the portable PoolMetrics struct.
func poolMetrics(st *pgxpool.Stat) PoolMetrics {
	if st == nil {
		return PoolMetrics{}
	}
	return PoolMetrics{
		AcquiredConns:           st.AcquiredConns(),
		IdleConns:               st.IdleConns(),
		TotalConns:              st.TotalConns(),
		MaxConns:                st.MaxConns(),
		AcquireCount:            st.AcquireCount(),
		EmptyAcquireCount:       st.EmptyAcquireCount(),
		CanceledAcquireCount:    st.CanceledAcquireCount(),
		NewConnsCount:           st.NewConnsCount(),
		MaxIdleDestroyCount:     st.MaxIdleDestroyCount(),
		MaxLifetimeDestroyCount: st.MaxLifetimeDestroyCount(),
	}
}

// buildPromMetricsRunFilter builds the prow_runs predicate set shared by the
// prommetrics summary queries. Unlike the dashboard trend filters it defaults
// the window to 14 days.
func buildPromMetricsRunFilter(filter TrendFilter) *sqlFilter {
	days := filter.Days
	if days <= 0 {
		days = 14
	}
	f := &sqlFilter{}
	f.and("r.started_at >= NOW() - make_interval(days => ?)", days)
	if filter.Platform != "" && filter.Platform != "all" {
		f.and("r.platform = ?", filter.Platform)
	}
	if filter.JobName != "" && filter.JobName != "all" {
		f.and("r.job_name = ?", filter.JobName)
	}
	jobTypeBranchFilterSQL(f, trendFilterValues(filter), "r")
	if filter.OnlySuccess {
		f.and("r.result = 'SUCCESS'")
	}
	return f
}

// SavePromHistograms upserts one build's transition histogram snapshots.
func (s *PostgresStore) SavePromHistograms(ctx context.Context, buildID string, hists []promdump.Histogram) error {
	if len(hists) == 0 {
		return nil
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin prom histograms tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for _, h := range hists {
		buckets := h.Buckets
		if buckets == nil {
			buckets = []promdump.HistogramBucket{}
		}
		payload, err := json.Marshal(buckets)
		if err != nil {
			return fmt.Errorf("marshal histogram buckets %s/%s: %w", buildID, h.MetricName, err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO prom_histograms (
				build_id, metric_name, resource_kind, "condition",
				sample_count, sample_sum, buckets, observed_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (build_id, metric_name, "condition") DO UPDATE SET
				resource_kind = EXCLUDED.resource_kind,
				sample_count = EXCLUDED.sample_count,
				sample_sum = EXCLUDED.sample_sum,
				buckets = EXCLUDED.buckets,
				observed_at = EXCLUDED.observed_at
		`,
			buildID, h.MetricName, h.ResourceKind, h.Condition,
			int64(h.SampleCount), h.SampleSum, payload, h.ObservedAt,
		)
		if err != nil {
			return fmt.Errorf("upsert prom histogram %s/%s: %w", buildID, h.MetricName, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit prom histograms tx: %w", err)
	}
	return nil
}

// GetPromMetricsSummary aggregates the transient gauges and transition
// histograms across the runs matching filter.
func (s *PostgresStore) GetPromMetricsSummary(ctx context.Context, filter TrendFilter) (*PromMetricsSummary, error) {
	base := buildPromMetricsRunFilter(filter)

	summary := &PromMetricsSummary{
		Gauges:     []PromGaugeStat{},
		Histograms: []PromHistogramStat{},
	}

	countQuery := fmt.Sprintf(`
		SELECT COUNT(DISTINCT u.build_id)
		FROM (
			SELECT build_id FROM prom_observations
			UNION
			SELECT build_id FROM prom_histograms
		) u
		JOIN prow_runs r ON r.build_id = u.build_id
		%s
	`, base.where())
	if err := s.pool.QueryRow(ctx, countQuery, base.args...).Scan(&summary.BuildsWithDump); err != nil {
		return nil, fmt.Errorf("count builds with prom dump: %w", err)
	}

	gaugeFilter := base.clone()
	if filter.Variant != "" && filter.Variant != "all" {
		gaugeFilter.and("po.variant = ?", filter.Variant)
	}
	gaugeQuery := fmt.Sprintf(`
		SELECT
			r.platform,
			po.metric_name,
			po."condition",
			po.resource_kind,
			COUNT(*) AS samples,
			COUNT(DISTINCT po.build_id) AS builds,
			percentile_cont(0.50) WITHIN GROUP (ORDER BY po.value_seconds) AS p50_sec,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY po.value_seconds) AS p95_sec,
			MIN(po.value_seconds) AS min_sec,
			MAX(po.value_seconds) AS max_sec
		FROM prom_observations po
		JOIN prow_runs r ON r.build_id = po.build_id
		%s
		GROUP BY r.platform, po.metric_name, po."condition", po.resource_kind
		ORDER BY r.platform, po.metric_name, po."condition"
	`, gaugeFilter.where())

	rows, err := s.pool.Query(ctx, gaugeQuery, gaugeFilter.args...)
	if err != nil {
		return nil, fmt.Errorf("query prom gauge stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			item                     PromGaugeStat
			p50, p95, minSec, maxSec float64
		)
		if err := rows.Scan(
			&item.Platform, &item.MetricName, &item.Condition, &item.ResourceKind,
			&item.Samples, &item.Builds, &p50, &p95, &minSec, &maxSec,
		); err != nil {
			return nil, err
		}
		item.P50Sec, item.P95Sec = &p50, &p95
		item.MinSec, item.MaxSec = &minSec, &maxSec
		summary.Gauges = append(summary.Gauges, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	histQuery := fmt.Sprintf(`
		SELECT
			r.platform,
			ph.metric_name,
			ph.resource_kind,
			ph."condition",
			ph.sample_count,
			ph.sample_sum,
			ph.buckets
		FROM prom_histograms ph
		JOIN prow_runs r ON r.build_id = ph.build_id
		%s
		ORDER BY r.platform, ph.metric_name, ph.resource_kind, ph."condition"
	`, base.where())

	hRows, err := s.pool.Query(ctx, histQuery, base.args...)
	if err != nil {
		return nil, fmt.Errorf("query prom histogram stats: %w", err)
	}
	defer hRows.Close()

	type histGroupKey struct {
		platform     string
		metricName   string
		resourceKind string
		condition    string
	}
	grouped := make(map[histGroupKey][]promdump.Histogram)
	for hRows.Next() {
		var (
			key        histGroupKey
			sampleCnt  int64
			sampleSum  float64
			bucketJSON []byte
		)
		if err := hRows.Scan(&key.platform, &key.metricName, &key.resourceKind, &key.condition, &sampleCnt, &sampleSum, &bucketJSON); err != nil {
			return nil, err
		}
		buckets := []promdump.HistogramBucket{}
		if len(bucketJSON) > 0 {
			if err := json.Unmarshal(bucketJSON, &buckets); err != nil {
				return nil, fmt.Errorf("decode prom histogram buckets: %w", err)
			}
		}
		grouped[key] = append(grouped[key], promdump.Histogram{
			MetricName:   key.metricName,
			ResourceKind: key.resourceKind,
			Condition:    key.condition,
			SampleCount:  uint64(sampleCnt),
			SampleSum:    sampleSum,
			Buckets:      buckets,
		})
	}
	if err := hRows.Err(); err != nil {
		return nil, err
	}

	for key, hists := range grouped {
		merged := promdump.MergeHistograms(hists)
		stat := PromHistogramStat{
			Platform:     key.platform,
			MetricName:   key.metricName,
			ResourceKind: key.resourceKind,
			Condition:    key.condition,
			Builds:       merged.Builds,
			SampleCount:  merged.SampleCount,
		}
		if merged.SampleCount > 0 {
			mean := merged.SampleSum / float64(merged.SampleCount)
			stat.MeanSec = &mean
		}
		if p50, ok := promdump.HistogramQuantile(0.50, merged.Buckets, merged.SampleCount); ok {
			stat.P50Sec = &p50
		}
		if p95, ok := promdump.HistogramQuantile(0.95, merged.Buckets, merged.SampleCount); ok {
			stat.P95Sec = &p95
		}
		if len(merged.Buckets) > 0 {
			last := merged.Buckets[len(merged.Buckets)-1]
			stat.MaxBucketLE = last.LE
			if last.Count < merged.SampleCount {
				stat.OverflowCount = merged.SampleCount - last.Count
			}
		} else {
			stat.OverflowCount = merged.SampleCount
		}
		summary.Histograms = append(summary.Histograms, stat)
	}

	sort.Slice(summary.Histograms, func(i, j int) bool {
		a, b := summary.Histograms[i], summary.Histograms[j]
		if a.Platform != b.Platform {
			return a.Platform < b.Platform
		}
		if a.ResourceKind != b.ResourceKind {
			return a.ResourceKind < b.ResourceKind
		}
		return a.Condition < b.Condition
	})

	return summary, nil
}
