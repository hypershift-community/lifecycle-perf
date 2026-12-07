-- 005_scraper_heartbeat.sql
-- Single-row heartbeat table recording the last time the scraper completed a
-- clean discovery pass, even when it found no new builds. Freshness queries
-- (GetHealthStatus, GetSummary) GREATEST this timestamp with MAX(prow_runs.scraped_at)
-- so a quiet period no longer looks like a stale-data outage.

CREATE TABLE IF NOT EXISTS scraper_heartbeat (
    id              SMALLINT PRIMARY KEY CHECK (id = 1),
    last_scraped_at TIMESTAMPTZ NOT NULL,
    discovered      INTEGER NOT NULL DEFAULT 0,
    scraped         INTEGER NOT NULL DEFAULT 0,
    failed          INTEGER NOT NULL DEFAULT 0
);
