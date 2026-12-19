//go:build integration

package pg_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	pg "github.com/a1exv1/go-platform-pg"
	"github.com/a1exv1/go-platform-pg/pgtest"
)

var srv *pgtest.Server

func TestMain(m *testing.M) {
	ctx := context.Background()
	var err error
	srv, err = pgtest.Start(ctx, pgtest.WithMigrate(func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "CREATE TABLE items (id int PRIMARY KEY, v int NOT NULL DEFAULT 0)")
		return err
	}))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if err := srv.Close(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// syncBuffer — буфер лога, безопасный для записи из горутин пула.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func bufLogger() (*slog.Logger, *syncBuffer) {
	b := &syncBuffer{}
	return slog.New(slog.NewTextHandler(b, nil)), b
}

func quietLogger() pg.Option { return pg.WithLogger(slog.New(slog.DiscardHandler)) }

// startDB создаёт и запускает DB; Stop — в Cleanup.
func startDB(t *testing.T, cfg pg.Config, opts ...pg.Option) *pg.DB {
	t.Helper()
	db, err := pg.New(cfg, append([]pg.Option{quietLogger()}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = db.Stop(ctx)
	})
	return db
}

// admin выполняет команду суперпользователем в базе cfg.Database.
func admin(t *testing.T, database, sql string, args ...any) {
	t.Helper()
	cfg := srv.AdminConfig()
	cfg.Database = database
	db := startDB(t, cfg)
	if _, err := db.Pool().Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// eventually опрашивает cond до успеха или таймаута.
func eventually(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met before timeout")
		}
		<-tick.C
	}
}

func countItems(t *testing.T, db *pg.DB) int {
	t.Helper()
	var n int
	if err := db.Pool().QueryRow(t.Context(), "SELECT count(*) FROM items").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
