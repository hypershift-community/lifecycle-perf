-- 004_sre_observability.sql
-- SRE observability: pod flap/restart-reason columns, runnability indexes and
-- read-only views Grafana can query without duplicating dashboard SQL.

ALTER TABLE pod_timings ADD COLUMN IF NOT EXISTS flapped BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE pod_timings ADD COLUMN IF NOT EXISTS restart_reason TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_pod_timings_flapped
    ON pod_timings (flapped);
CREATE INDEX IF NOT EXISTS idx_pod_timings_build_flapped
    ON pod_timings (build_id, flapped);
CREATE INDEX IF NOT EXISTS idx_cluster_timings_release
    ON cluster_timings (release_version);
CREATE INDEX IF NOT EXISTS idx_prow_runs_started
    ON prow_runs (started_at DESC);
CREATE INDEX IF NOT EXISTS idx_prow_runs_result_started
    ON prow_runs (result, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_milestone_timings_milestone_transition
    ON milestone_timings (milestone, transition_time DESC);

-- v_run_outcomes classifies every run once so dashboards, Grafana panels and
-- the Go pass-rate query all agree on what "ran without provisioning a
-- cluster" means. Order of the CASE arms matters: a run that never brought up
-- a cluster is classified no_clusters even if Prow reported ABORTED, because
-- that is the failure mode operators actually need to separate from real
-- provisioning failures.
--
-- Views are dropped first so a future redefinition can change column order,
-- which CREATE OR REPLACE VIEW alone cannot do.
DROP VIEW IF EXISTS v_run_outcomes;
CREATE OR REPLACE VIEW v_run_outcomes AS
SELECT
    r.build_id,
    r.platform,
    r.job_name,
    r.result,
    r.started_at,
    COALESCE(r.duration_seconds, 0) AS duration_seconds,
    r.cluster_count,
    COALESCE(r.base_sha, '') AS base_sha,
    r.pr_number,
    CASE
        WHEN r.result = 'SUCCESS' THEN 'success'
        WHEN r.cluster_count = 0 OR COALESCE(r.duration_seconds, 0) < 60 THEN 'no_clusters'
        WHEN r.result = 'ABORTED' THEN 'aborted'
        ELSE 'failure'
    END AS outcome_class
FROM prow_runs r;

-- v_cluster_milestones flattens runs, clusters and milestones into one wide
-- table for ad-hoc Grafana queries.
DROP VIEW IF EXISTS v_cluster_milestones;
CREATE OR REPLACE VIEW v_cluster_milestones AS
SELECT
    r.build_id,
    r.platform,
    r.job_name,
    r.result,
    r.started_at,
    r.pr_number,
    COALESCE(r.base_sha, '') AS base_sha,
    CASE
        WHEN r.result = 'SUCCESS' THEN 'success'
        WHEN r.cluster_count = 0 OR COALESCE(r.duration_seconds, 0) < 60 THEN 'no_clusters'
        WHEN r.result = 'ABORTED' THEN 'aborted'
        ELSE 'failure'
    END AS outcome_class,
    ct.id AS cluster_id,
    ct.variant,
    ct.cluster_name,
    COALESCE(ct.release_version, '') AS release_version,
    ct.creation_time,
    ct.control_plane_ready_sec,
    ct.initial_version_ready_sec,
    ct.nodepool_ready_sec,
    mt.resource_kind,
    mt.resource_name,
    mt.milestone,
    mt.prom_metric_name,
    mt.status,
    mt.transition_time,
    mt.duration_seconds,
    mt.flapped_likely
FROM milestone_timings mt
JOIN cluster_timings ct ON ct.id = mt.cluster_id
JOIN prow_runs r ON r.build_id = mt.build_id;

-- v_phase_durations derives per-cluster phase durations from consecutive
-- milestone transitions. Flapped transitions are ignored so a late re-fired
-- condition cannot stretch or collapse a phase. Durations are clamped at 0 to
-- absorb clock skew between the API server timestamps.
DROP VIEW IF EXISTS v_phase_durations;
CREATE OR REPLACE VIEW v_phase_durations AS
WITH pivoted AS (
    SELECT
        ct.id AS cluster_id,
        r.build_id,
        r.started_at,
        r.job_name,
        r.result,
        r.pr_number,
        ct.platform,
        ct.variant,
        ct.cluster_name,
        COALESCE(ct.release_version, '') AS release_version,
        ct.creation_time,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'InfrastructureReady') AS t_infra,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'EtcdAvailable') AS t_etcd,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'KubeAPIServerAvailable') AS t_kas,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'ControlPlaneVersionCompleted') AS t_cp_version,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'Available' AND mt.resource_kind = 'HostedCluster') AS t_available,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'Ready' AND mt.resource_kind = 'NodePool') AS t_nodepool_ready,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'InitialVersionRollout') AS t_initial_version,
        MAX(mt.transition_time) FILTER (WHERE mt.milestone = 'ClusterVersionAvailable') AS t_cluster_version
    FROM cluster_timings ct
    JOIN prow_runs r ON r.build_id = ct.build_id
    LEFT JOIN milestone_timings mt
        ON mt.cluster_id = ct.id AND mt.flapped_likely = FALSE
    GROUP BY ct.id, r.build_id
),
endpoints AS (
    SELECT
        pivoted.*,
        COALESCE(t_cp_version, t_available) AS t_control_plane,
        COALESCE(t_initial_version, t_cluster_version) AS t_version_rollout
    FROM pivoted
)
SELECT
    cluster_id, build_id, started_at, job_name, result, pr_number,
    platform, variant, cluster_name, release_version, creation_time,
    phase_order, phase_name, plane,
    GREATEST(EXTRACT(EPOCH FROM (phase_end - phase_start)), 0)::double precision AS duration_seconds
FROM (
    SELECT
        endpoints.*,
        1 AS phase_order, 'Infra Ready' AS phase_name, 'control_plane' AS plane,
        creation_time AS phase_start, t_infra AS phase_end
    FROM endpoints
    UNION ALL
    SELECT endpoints.*, 2, 'Etcd Ready', 'control_plane', t_infra, t_etcd FROM endpoints
    UNION ALL
    SELECT endpoints.*, 3, 'KAS Ready', 'control_plane', t_etcd, t_kas FROM endpoints
    UNION ALL
    SELECT endpoints.*, 4, 'CP Version Complete', 'control_plane', t_kas, t_control_plane FROM endpoints
    UNION ALL
    SELECT endpoints.*, 5, 'Nodes Ready', 'data_plane', t_control_plane, t_nodepool_ready FROM endpoints
    UNION ALL
    SELECT endpoints.*, 6, 'ClusterVersion Rollout', 'data_plane', t_nodepool_ready, t_version_rollout FROM endpoints
) phases
WHERE phase_start IS NOT NULL AND phase_end IS NOT NULL;
