package pg

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// slowEnv — DB с логом в буфер; запрос «длится» d за счёт сдвига начала.
type slowEnv struct {
	db   *DB
	logs *bytes.Buffer
}

func newSlowEnv(t *testing.T, threshold time.Duration) slowEnv {
	t.Helper()
	var logs bytes.Buffer
	cfg := telemetryConfig()
	cfg.SlowQueryThreshold = threshold
	db, err := New(cfg, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(context.Background()) })
	return slowEnv{db: db, logs: &logs}
}

func (e slowEnv) query(sql string, d time.Duration) {
	ctx := e.db.tel.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: sql, Args: []any{"secret-arg"}})
	opFrom(ctx).start = time.Now().Add(-d)
	e.db.tel.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
}

func TestSlowQueryLogged(t *testing.T) {
	t.Parallel()
	const sql = "-- name: GetOrder :one\nSELECT * FROM orders WHERE note = 'literal'"
	e := newSlowEnv(t, 100*time.Millisecond)
	e.query(sql, 150*time.Millisecond)
	out := e.logs.String()
	if strings.Count(out, "pg: slow query") != 1 || !strings.Contains(out, "level=WARN") {
		t.Fatalf("log = %q, want one warning", out)
	}
	for _, want := range []string{"query=GetOrder", "duration=", "threshold=100ms"} {
		if !strings.Contains(out, want) {
			t.Errorf("log = %q, want %q", out, want)
		}
	}
	for _, leak := range []string{"SELECT", "literal", "secret-arg"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q: %q", leak, out)
		}
	}
}

func TestSlowQueryBelowThreshold(t *testing.T) {
	t.Parallel()
	e := newSlowEnv(t, 100*time.Millisecond)
	e.query("SELECT 1", 50*time.Millisecond)
	if strings.Contains(e.logs.String(), "slow query") {
		t.Fatalf("log = %q, want nothing", e.logs.String())
	}
}

func TestSlowQueryDisabled(t *testing.T) {
	t.Parallel()
	e := newSlowEnv(t, 0)
	e.query("SELECT 1", time.Hour)
	if strings.Contains(e.logs.String(), "slow query") {
		t.Fatalf("log = %q, want nothing with threshold 0", e.logs.String())
	}
}

func TestSlowQueryUnnamed(t *testing.T) {
	t.Parallel()
	e := newSlowEnv(t, time.Millisecond)
	e.query("SELECT 1", time.Second)
	if !strings.Contains(e.logs.String(), "query=unnamed") {
		t.Fatalf("log = %q, want query=unnamed", e.logs.String())
	}
}
