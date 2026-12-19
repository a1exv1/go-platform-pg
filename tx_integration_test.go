//go:build integration

package pg_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	pg "github.com/a1exv1/go-platform-pg"
)

func TestSerializableRetry(t *testing.T) {
	t.Parallel()
	db := startDB(t, srv.Config(t))
	if _, err := db.Pool().Exec(t.Context(), "INSERT INTO items (id, v) VALUES (1, 0)"); err != nil {
		t.Fatal(err)
	}
	tx := db.Transactor(pg.TxIsolation(pgx.Serializable), pg.TxRetry(5))
	var calls atomic.Int32
	var read sync.WaitGroup // оба прочитали строку в первой попытке
	read.Add(2)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			first := true
			errs[i] = tx.Do(t.Context(), func(ctx context.Context) error {
				calls.Add(1)
				var v int
				if err := db.Executor(ctx).QueryRow(ctx, "SELECT v FROM items WHERE id = 1").Scan(&v); err != nil {
					return err
				}
				if first {
					first = false
					read.Done()
					read.Wait()
				}
				_, err := db.Executor(ctx).Exec(ctx, "UPDATE items SET v = $1 WHERE id = 1", v+1)
				return err
			})
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
	var v int
	if err := db.Pool().QueryRow(t.Context(), "SELECT v FROM items WHERE id = 1").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != 2 || calls.Load() < 3 {
		t.Fatalf("v = %d after %d calls, want 2 after at least 3 (one retry)", v, calls.Load())
	}
}

func TestCancelBetweenQueries(t *testing.T) {
	t.Parallel()
	db := startDB(t, srv.Config(t))
	before := db.Pool().Stat().TotalConns()
	ctx, cancel := context.WithCancel(t.Context())
	err := db.Do(ctx, func(ctx context.Context) error {
		if _, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (1)"); err != nil {
			return err
		}
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Do = %v, want context.Canceled", err)
	}
	if after := db.Pool().Stat().TotalConns(); after != before {
		t.Fatalf("connections %d → %d: rollback destroyed the connection", before, after)
	}
	if n := countItems(t, db); n != 0 {
		t.Fatalf("items = %d, want rolled back", n)
	}
}

func TestCancelDuringQuery(t *testing.T) {
	t.Parallel()
	db := startDB(t, srv.Config(t))
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	err := db.Do(ctx, func(ctx context.Context) error {
		if _, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (1)"); err != nil {
			return err
		}
		_, err := db.Executor(ctx).Exec(ctx, "SELECT pg_sleep(5)")
		return err
	})
	if err == nil {
		t.Fatal("Do = nil, want error after cancel during query")
	}
	if err := db.Do(t.Context(), func(ctx context.Context) error {
		_, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (2)")
		return err
	}); err != nil {
		t.Fatalf("Do after cancel = %v", err)
	}
	var ids []int
	rows, _ := db.Pool().Query(t.Context(), "SELECT id FROM items")
	ids, err = pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || len(ids) != 1 || ids[0] != 2 {
		t.Fatalf("items = %v (%v), want only 2", ids, err)
	}
}

func TestDoRollbackAfterUnclosedRows(t *testing.T) {
	t.Parallel()
	db, err := pg.New(srv.Config(t), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	errFn := errors.New("fn failed")
	err = db.Do(t.Context(), func(ctx context.Context) error {
		if _, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (1)"); err != nil {
			return err
		}
		_, err := db.Executor(ctx).Query(ctx, "SELECT generate_series(1, 100000)") //nolint:sqlclosecheck // тест проверяет незакрытые Rows
		if err != nil {
			return err
		}
		return errFn
	})
	if !errors.Is(err, errFn) {
		t.Fatalf("Do = %v, want fn error", err)
	}
	if n := countItems(t, db); n != 0 {
		t.Fatalf("items = %d, want rolled back", n)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := db.Stop(ctx); err != nil {
		t.Fatalf("Stop = %v: connection leaked", err)
	}
}

func TestHooksAfterRealCommit(t *testing.T) {
	t.Parallel()
	db := startDB(t, srv.Config(t))
	seen := -1
	err := db.Do(t.Context(), func(ctx context.Context) error {
		db.AfterCommit(ctx, func(ctx context.Context) {
			if err := db.Executor(ctx).QueryRow(ctx, "SELECT count(*) FROM items").Scan(&seen); err != nil {
				t.Error(err)
			}
		})
		_, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (1)")
		return err
	})
	if err != nil || seen != 1 {
		t.Fatalf("Do = %v, hook saw %d rows, want 1", err, seen)
	}
}

func TestDetachSurvivesRollback(t *testing.T) {
	t.Parallel()
	db := startDB(t, srv.Config(t))
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		if _, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (1)"); err != nil {
			return err
		}
		audit := db.Detach(ctx)
		if _, err := db.Executor(audit).Exec(audit, "INSERT INTO items (id) VALUES (2)"); err != nil {
			return err
		}
		return errors.New("roll back")
	})
	var id int
	if err := db.Pool().QueryRow(t.Context(), "SELECT id FROM items").Scan(&id); err != nil || id != 2 {
		t.Fatalf("items = %d (%v), want only the detached row 2", id, err)
	}
}

func TestSavepointAgainstServer(t *testing.T) {
	t.Parallel()
	db := startDB(t, srv.Config(t))
	sp := db.Transactor(pg.TxSavepoint())
	err := db.Do(t.Context(), func(ctx context.Context) error {
		if _, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (1)"); err != nil {
			return err
		}
		// Ошибка запроса внутри savepoint не ломает внешнюю транзакцию.
		_ = sp.Do(ctx, func(ctx context.Context) error {
			_, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (1)")
			return err
		})
		_, err := db.Executor(ctx).Exec(ctx, "INSERT INTO items (id) VALUES (2)")
		return err
	})
	if err != nil || countItems(t, db) != 2 {
		t.Fatalf("Do = %v, items = %d, want 2", err, countItems(t, db))
	}
}
