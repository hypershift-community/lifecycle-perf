CREATE TABLE IF NOT EXISTS prow_runs (
    build_id         TEXT PRIMARY KEY,
    job_name         TEXT NOT NULL,
    job_type         TEXT NOT NULL,
    platform         TEXT NOT NULL,
    branch           TEXT NOT NULL,
    pr_number        INTEGER,
    pr_author        TEXT,
    pr_title         TEXT,
    base_sha         TEXT,
    head_sha         TEXT,
    result           TEXT NOT NULL,
    started_at       TIMESTAMPTZ NOT NULL,
    duration_seconds DOUBLE PRECISION,
    spyglass_url     TEXT NOT NULL,
    gcs_prefix       TEXT NOT NULL,
    cluster_count    INTEGER NOT NULL DEFAULT 0,
    scraped_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_prow_runs_job_started ON prow_runs (job_name, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_prow_runs_platform_started ON prow_runs (platform, started_at DESC);

CREATE TABLE IF NOT EXISTS cluster_timings (
    id                        BIGSERIAL PRIMARY KEY,
    build_id                  TEXT NOT NULL REFERENCES prow_runs(build_id) ON DELETE CASCADE,
    variant                   TEXT NOT NULL,
    cluster_name              TEXT NOT NULL,
    platform                  TEXT NOT NULL,
    topology                  TEXT,
    release_version           TEXT,
    creation_time             TIMESTAMPTZ NOT NULL,
    control_plane_ready_sec   DOUBLE PRECISION,
    initial_version_ready_sec DOUBLE PRECISION,
    nodepool_ready_sec        DOUBLE PRECISION,
    UNIQUE (build_id, cluster_name)
);

CREATE INDEX IF NOT EXISTS idx_cluster_timings_variant ON cluster_timings (platform, variant);
CREATE INDEX IF NOT EXISTS idx_cluster_timings_build ON cluster_timings (build_id);

CREATE TABLE IF NOT EXISTS milestone_timings (
    id               BIGSERIAL PRIMARY KEY,
    cluster_id       BIGINT NOT NULL REFERENCES cluster_timings(id) ON DELETE CASCADE,
    build_id         TEXT NOT NULL REFERENCES prow_runs(build_id) ON DELETE CASCADE,
    resource_kind    TEXT NOT NULL,
    resource_name    TEXT NOT NULL,
    milestone        TEXT NOT NULL,
    prom_metric_name TEXT NOT NULL,
    status           TEXT NOT NULL,
    transition_time  TIMESTAMPTZ NOT NULL,
    duration_seconds DOUBLE PRECISION NOT NULL,
    flapped_likely   BOOLEAN NOT NULL DEFAULT FALSE,
    UNIQUE (cluster_id, resource_kind, resource_name, milestone)
);

CREATE INDEX IF NOT EXISTS idx_milestone_timings_lookup
    ON milestone_timings (milestone, flapped_likely, build_id);
CREATE INDEX IF NOT EXISTS idx_milestone_timings_cluster
    ON milestone_timings (cluster_id);
