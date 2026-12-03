package store

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type fakeLockConn struct {
	mu           sync.Mutex
	execCalls    int
	releaseCalls int
	execErr      error
	forceClosed  int
	unlockKey    int64
	ctxErr       error
}

func (f *fakeLockConn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execCalls++
	f.ctxErr = ctx.Err()
	if len(args) == 1 {
		if key, ok := args[0].(int64); ok {
			f.unlockKey = key
		}
	}
	if f.execErr != nil {
		return pgconn.CommandTag{}, f.execErr
	}
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (f *fakeLockConn) Release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseCalls++
}

func (f *fakeLockConn) forceClose() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forceClosed++
}

func TestScrapeLockReleaseIsIdempotent(t *testing.T) {
	conn := &fakeLockConn{}
	release := newScrapeLockRelease(conn, scrapeAdvisoryLockKey)

	if err := release(context.Background()); err != nil {
		t.Fatalf("first release: %v", err)
	}
	if err := release(context.Background()); err != nil {
		t.Fatalf("second release: %v", err)
	}

	if conn.execCalls != 1 {
		t.Errorf("unlock executed %d times, want 1", conn.execCalls)
	}
	if conn.releaseCalls != 1 {
		t.Errorf("connection released %d times, want 1", conn.releaseCalls)
	}
	if conn.unlockKey != scrapeAdvisoryLockKey {
		t.Errorf("unlock key = %d, want %d", conn.unlockKey, scrapeAdvisoryLockKey)
	}
}

func TestScrapeLockReleaseReusesCanceledContextFallback(t *testing.T) {
	conn := &fakeLockConn{}
	release := newScrapeLockRelease(conn, scrapeAdvisoryLockKey)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := release(ctx); err != nil {
		t.Fatalf("release with canceled context: %v", err)
	}
	if conn.ctxErr != nil {
		t.Errorf("unlock ran with canceled context: %v", conn.ctxErr)
	}
	if conn.releaseCalls != 1 {
		t.Errorf("connection released %d times, want 1", conn.releaseCalls)
	}
}

func TestScrapeLockReleasePropagatesUnlockError(t *testing.T) {
	wantErr := errors.New("connection closed")
	conn := &fakeLockConn{execErr: wantErr}
	release := newScrapeLockRelease(conn, scrapeAdvisoryLockKey)

	err := release(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("release err = %v, want wrapping %v", err, wantErr)
	}
	if conn.forceClosed != 1 {
		t.Errorf("connection force-closed %d times, want 1 on unlock error", conn.forceClosed)
	}
	if conn.releaseCalls != 0 {
		t.Errorf("connection returned to pool %d times, want 0 after failed unlock", conn.releaseCalls)
	}

	if err := release(context.Background()); !errors.Is(err, wantErr) {
		t.Errorf("second release err = %v, want %v", err, wantErr)
	}
	if conn.execCalls != 1 {
		t.Errorf("unlock executed %d times, want 1", conn.execCalls)
	}
}
