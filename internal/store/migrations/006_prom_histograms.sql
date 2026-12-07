CREATE TABLE IF NOT EXISTS prom_histograms (
    id            BIGSERIAL PRIMARY KEY,
    build_id      TEXT NOT NULL REFERENCES prow_runs(build_id) ON DELETE CASCADE,
    metric_name   TEXT NOT NULL,
    resource_kind TEXT NOT NULL DEFAULT '',
    "condition"   TEXT NOT NULL,
    sample_count  BIGINT NOT NULL,
    sample_sum    DOUBLE PRECISION NOT NULL,
    buckets       JSONB NOT NULL DEFAULT '[]'::jsonb,
    observed_at   TIMESTAMPTZ NOT NULL,
    UNIQUE (build_id, metric_name, "condition")
);

CREATE INDEX IF NOT EXISTS idx_prom_histograms_lookup
    ON prom_histograms (metric_name, "condition", observed_at DESC);
