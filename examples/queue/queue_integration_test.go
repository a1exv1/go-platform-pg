//go:build integration

package queue_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	pg "github.com/a1exv1/go-platform-pg"
	"github.com/a1exv1/go-platform-pg/examples/queue"
	"github.com/a1exv1/go-platform-pg/pgtest"
)

var srv *pgtest.Server

func TestMain(m *testing.M) {
	ctx := context.Background()
	var err error
	srv, err = pgtest.Start(ctx, pgtest.WithMigrate(migrate))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = srv.Close(ctx)
	os.Exit(code)
}

// migrate создаёт таблицу сервиса и схему River в шаблонной базе.
// Мигратору River нужен пул: он открывается на время миграции по
// параметрам соединения шаблона.
func migrate(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, "CREATE TABLE orders (id bigint PRIMARY KEY)"); err != nil {
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig(conn))
	if err != nil {
		return err
	}
	defer pool.Close()
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return err
	}
	_, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
	return err
}

func poolConfig(conn *pgx.Conn) *pgxpool.Config {
	cfg, err := pgxpool.ParseConfig("")
	if err != nil {
		panic(err)
	}
	cfg.ConnConfig = conn.Config().Copy()
	cfg.MaxConns = 1
	return cfg
}

func setup(t *testing.T) (*pg.DB, *queue.Queue) {
	t.Helper()
	db := srv.DB(t, pg.WithLogger(slog.New(slog.DiscardHandler)))
	client, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return db, queue.New(db, client)
}

func jobs(t *testing.T, db *pg.DB) int {
	t.Helper()
	var n int
	if err := db.Pool().QueryRow(t.Context(), "SELECT count(*) FROM river_job WHERE kind = 'report'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func placeOrder(db *pg.DB, q *queue.Queue, id int64, fail bool) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if _, err := db.Executor(ctx).Exec(ctx, "INSERT INTO orders (id) VALUES ($1)", id); err != nil {
			return err
		}
		if err := q.EnqueueReport(ctx, id); err != nil {
			return err
		}
		if fail {
			return errors.New("use case failed after enqueue")
		}
		return nil
	}
}

func TestEnqueueInSameTx(t *testing.T) {
	t.Parallel()
	db, q := setup(t)
	if err := db.Do(t.Context(), placeOrder(db, q, 1, true)); err == nil {
		t.Fatal("Do = nil, want the use case error")
	}
	if n := jobs(t, db); n != 0 {
		t.Fatalf("jobs after rollback = %d, want 0", n)
	}
	if err := db.Do(t.Context(), placeOrder(db, q, 2, false)); err != nil {
		t.Fatal(err)
	}
	if n := jobs(t, db); n != 1 {
		t.Fatalf("jobs after commit = %d, want 1", n)
	}
}

func TestEnqueueOutsideTx(t *testing.T) {
	t.Parallel()
	_, q := setup(t)
	if err := q.EnqueueReport(t.Context(), 1); !errors.Is(err, queue.ErrNoTx) {
		t.Fatalf("EnqueueReport outside Do = %v, want ErrNoTx", err)
	}
}

func TestRiverCannotCommitOwnedTx(t *testing.T) {
	t.Parallel()
	db, _ := setup(t)
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		tx, _ := db.Tx(ctx)
		if err := tx.Commit(ctx); !errors.Is(err, pg.ErrTxOwned) {
			t.Errorf("Commit = %v, want ErrTxOwned", err)
		}
		return nil
	})
}
