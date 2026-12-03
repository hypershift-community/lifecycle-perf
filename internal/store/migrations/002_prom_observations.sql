CREATE TABLE IF NOT EXISTS prom_observations (
    id                BIGSERIAL PRIMARY KEY,
    build_id          TEXT NOT NULL REFERENCES prow_runs(build_id) ON DELETE CASCADE,
    metric_name       TEXT NOT NULL,
    cluster_namespace TEXT NOT NULL DEFAULT '',
    cluster_name      TEXT NOT NULL DEFAULT '',
    variant           TEXT NOT NULL DEFAULT '',
    "condition"       TEXT NOT NULL DEFAULT '',
    resource_kind     TEXT NOT NULL DEFAULT '',
    value_seconds     DOUBLE PRECISION NOT NULL,
    observed_at       TIMESTAMPTZ NOT NULL,
    UNIQUE (build_id, metric_name, cluster_namespace, cluster_name, "condition")
);

CREATE INDEX IF NOT EXISTS idx_prom_observations_lookup
    ON prom_observations (metric_name, variant, observed_at DESC);
