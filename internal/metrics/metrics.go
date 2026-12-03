// Package metrics exposes low-cardinality lifecycle telemetry in Prometheus
// text exposition format.
//
// The package deliberately depends only on the standard library. Callers adapt
// their persistence layer to the narrow SnapshotProvider interface so that
// database concerns never leak into the exposition path.
package metrics

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
)

const scrapeTimeout = 5 * time.Second

// SnapshotProvider supplies one pre-computed, low-cardinality view of the
// lifecycle data. Implementations should avoid per-build or per-cluster labels;
// the exposition layer intentionally cannot express them.
type SnapshotProvider interface {
	Snapshot(ctx context.Context) (Snapshot, error)
}

// SnapshotProviderFunc adapts a function to SnapshotProvider.
type SnapshotProviderFunc func(ctx context.Context) (Snapshot, error)

// Snapshot implements SnapshotProvider.
func (f SnapshotProviderFunc) Snapshot(ctx context.Context) (Snapshot, error) {
	return f(ctx)
}

// Snapshot is the pre-computed telemetry rendered by Handler.
type Snapshot struct {
	LastScrapedAt time.Time
	NewestRunAt   time.Time
	ScrapeLagSec  float64
	DBUp          bool
	Pool          PoolStats
	Platforms     []PlatformOutcomes
	Milestones    []MilestoneQuantiles
	SlowModes     []SlowModeRatio
}

// PoolStats contains pgxpool connection counts. It is a plain value type so
// the metrics package does not import pgx.
type PoolStats struct {
	AcquiredConns int32
	IdleConns     int32
	TotalConns    int32
	MaxConns      int32
}

// PlatformOutcomes carries run outcomes and the derived pass-rate ratio for a
// single platform. Outcome counts are emitted for every platform, including
// zeros, so dashboards do not need special cases for missing outcomes.
type PlatformOutcomes struct {
	Platform      string
	Success       int64
	Failure       int64
	Aborted       int64
	NoClusters    int64
	PassRateRatio float64
}

// MilestoneQuantiles carries pre-computed lifecycle quantiles for one
// (platform, variant, milestone) tuple. Build IDs are intentionally absent.
type MilestoneQuantiles struct {
	Platform  string
	Variant   string
	Milestone string
	P50Sec    float64
	P95Sec    float64
	Samples   int64
}

// SlowModeRatio records the share of initial-version rollouts slower than the
// slow-mode threshold for a platform.
type SlowModeRatio struct {
	Platform   string
	SlowRatio  float64
	SlowCount  int64
	TotalCount int64
}

// Metrics owns the HTTP RED state and renders snapshots on demand. It is safe
// for concurrent use by HTTP servers and tests.
type Metrics struct {
	provider SnapshotProvider
	http     httpMetrics
}

// New creates a Metrics that reads snapshots from provider. A nil provider is
// valid and renders a healthy-format response with hcp_perf_db_up 0.
func New(provider SnapshotProvider) *Metrics {
	return &Metrics{provider: provider}
}

// Handler serves the Prometheus text exposition for the current snapshot and
// the in-process HTTP RED counters. Snapshot failures degrade gracefully: the
// response remains valid and exposes hcp_perf_db_up 0.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snapshot, err := m.readSnapshot(r.Context())
		if err != nil {
			snapshot = Snapshot{DBUp: false}
		}

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, m.render(snapshot, m.http.snapshot()))
	})
}

func (m *Metrics) readSnapshot(ctx context.Context) (Snapshot, error) {
	if m.provider == nil {
		return Snapshot{}, errors.New("metrics: nil snapshot provider")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, scrapeTimeout)
		defer cancel()
	}
	return m.provider.Snapshot(ctx)
}
