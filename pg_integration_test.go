//go:build integration

package pg_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	pg "github.com/a1exv1/go-platform-pg"
)

func TestStartStop(t *testing.T) {
	t.Parallel()
	log, logs := bufLogger()
	db, err := pg.New(srv.Config(t), pg.WithLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool().Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Stop(t.Context()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	for _, want := range []string{"pg: started", "pg: stopped"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q: %s", want, logs.String())
		}
	}
}

func TestStopReturnsOnDeadlineWithHeldConn(t *testing.T) {
	t.Parallel()
	db, err := pg.New(srv.Config(t), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err = db.Stop(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "connections still in use") {
		t.Fatalf("Stop = %v, want deadline error about connections in use", err)
	}
	conn.Release()
	ctx2, cancel2 := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel2()
	if err := db.Stop(ctx2); err != nil {
		t.Fatalf("Stop after release = %v", err)
	}
}

func TestCheckFailsWhenServerDown(t *testing.T) {
	t.Parallel()
	cfg := srv.Config(t)
	db := startDB(t, cfg)
	if err := db.Check(t.Context()); err != nil {
		t.Fatalf("Check on a live server = %v", err)
	}
	admin(t, "postgres", "ALTER DATABASE "+cfg.Database+" WITH ALLOW_CONNECTIONS false")
	admin(t, "postgres", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1", cfg.Database)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := db.Check(ctx); err == nil {
		t.Fatal("Check = nil with the database unavailable")
	}
}

func TestTLSWarning(t *testing.T) {
	t.Parallel()
	cfg := srv.Config(t)
	cfg.SSLMode = "prefer"
	log, logs := bufLogger()
	_ = startDB(t, cfg, pg.WithLogger(log))
	if n := strings.Count(logs.String(), "pg: connection is not encrypted"); n != 1 {
		t.Fatalf("warnings = %d, want 1:\n%s", n, logs.String())
	}
	cfg2 := srv.Config(t)
	log2, logs2 := bufLogger()
	_ = startDB(t, cfg2, pg.WithLogger(log2))
	if strings.Contains(logs2.String(), "not encrypted") {
		t.Fatalf("warning with SSLMode disable:\n%s", logs2.String())
	}
}

// TestStartFailureHonoursContext: при ошибке Start ждёт закрытия пула не
// дольше ctx, даже если соединение пула кто-то держит.
func TestStartFailureHonoursContext(t *testing.T) {
	t.Parallel()
	db, err := pg.New(srv.Config(t), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() { done <- db.Start(ctx) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Start = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Start did not return after ctx was cancelled while a connection is held")
	}
	conn.Release()
	stop, cancelStop := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelStop()
	if err := db.Stop(stop); err != nil {
		t.Fatalf("Stop after release = %v", err)
	}
}
