CREATE TABLE IF NOT EXISTS pod_timings (
    id                       BIGSERIAL PRIMARY KEY,
    build_id                 TEXT NOT NULL REFERENCES prow_runs(build_id) ON DELETE CASCADE,
    platform                 TEXT NOT NULL,
    variant                  TEXT NOT NULL,
    cluster_name             TEXT NOT NULL,
    component                TEXT NOT NULL,
    pod_name                 TEXT NOT NULL,
    creation_time            TIMESTAMPTZ NOT NULL,
    scheduled_sec            DOUBLE PRECISION,
    initialized_sec          DOUBLE PRECISION,
    ready_sec                DOUBLE PRECISION,
    since_cluster_creation_sec DOUBLE PRECISION,
    restart_count            INTEGER NOT NULL DEFAULT 0,
    UNIQUE (build_id, cluster_name, pod_name)
);

CREATE INDEX IF NOT EXISTS idx_pod_timings_component
    ON pod_timings (platform, variant, component);
CREATE INDEX IF NOT EXISTS idx_pod_timings_build_cluster
    ON pod_timings (build_id, cluster_name);

CREATE TABLE IF NOT EXISTS teardown_timings (
    id                 BIGSERIAL PRIMARY KEY,
    build_id           TEXT NOT NULL REFERENCES prow_runs(build_id) ON DELETE CASCADE,
    platform           TEXT NOT NULL,
    variant            TEXT NOT NULL,
    cluster_name       TEXT NOT NULL,
    started_at         TIMESTAMPTZ NOT NULL,
    hc_destroy_sec     DOUBLE PRECISION,
    infra_destroy_sec  DOUBLE PRECISION,
    total_destroy_sec  DOUBLE PRECISION,
    succeeded          BOOLEAN NOT NULL DEFAULT FALSE,
    UNIQUE (build_id, cluster_name)
);

CREATE INDEX IF NOT EXISTS idx_teardown_timings_variant
    ON teardown_timings (platform, variant);
CREATE INDEX IF NOT EXISTS idx_teardown_timings_build
    ON teardown_timings (build_id);
