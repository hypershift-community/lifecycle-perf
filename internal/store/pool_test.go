package store

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTunePoolConfig(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://user:pass@localhost:5432/lifecycle_perf")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}

	tunePoolConfig(cfg)

	if cfg.MaxConns != 12 || cfg.MinConns != 1 {
		t.Errorf("pool size = %d/%d, want 12/1", cfg.MaxConns, cfg.MinConns)
	}
	if cfg.MaxConnLifetime != 30*time.Minute {
		t.Errorf("MaxConnLifetime = %v, want 30m", cfg.MaxConnLifetime)
	}
	if cfg.MaxConnIdleTime != 5*time.Minute {
		t.Errorf("MaxConnIdleTime = %v, want 5m", cfg.MaxConnIdleTime)
	}
	if got := cfg.ConnConfig.RuntimeParams["statement_timeout"]; got != "30000" {
		t.Errorf("statement_timeout = %q, want 30000", got)
	}
}

func TestTunePoolConfigKeepsOperatorOverrides(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(
		"postgres://user:pass@localhost:5432/lifecycle_perf?pool_max_conn_idle_time=90s&statement_timeout=9000")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}

	tunePoolConfig(cfg)

	if cfg.MaxConnIdleTime != 90*time.Second {
		t.Errorf("MaxConnIdleTime = %v, want the operator's 90s", cfg.MaxConnIdleTime)
	}
	if got := cfg.ConnConfig.RuntimeParams["statement_timeout"]; got != "9000" {
		t.Errorf("statement_timeout = %q, want the operator's 9000", got)
	}
}

func TestTunePoolConfigInitializesRuntimeParams(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://user:pass@localhost:5432/lifecycle_perf")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.ConnConfig.RuntimeParams = nil

	tunePoolConfig(cfg)

	if got := cfg.ConnConfig.RuntimeParams["statement_timeout"]; got != "30000" {
		t.Errorf("statement_timeout = %q, want 30000 with nil RuntimeParams", got)
	}
}
