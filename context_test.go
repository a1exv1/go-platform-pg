package pg

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestExecutorAndTx(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	if e, ok := db.Executor(t.Context()).(*pgxpool.Pool); !ok || e != db.Pool() {
		t.Fatalf("Executor outside tx = %T, want the pool", db.Executor(t.Context()))
	}
	if tx, ok := db.Tx(t.Context()); ok || tx != nil {
		t.Fatalf("Tx outside tx = %v, %v", tx, ok)
	}
	err := db.Do(t.Context(), func(ctx context.Context) error {
		tx, ok := db.Tx(ctx)
		if !ok {
			t.Fatal("Tx inside Do = false")
		}
		if e := db.Executor(ctx); e != tx {
			t.Errorf("Executor and Tx return different values: %v vs %v", e, tx)
		}
		if err := tx.Commit(ctx); !errors.Is(err, ErrTxOwned) {
			t.Errorf("Commit = %v, want ErrTxOwned", err)
		}
		if err := tx.Rollback(ctx); !errors.Is(err, ErrTxOwned) {
			t.Errorf("Rollback = %v, want ErrTxOwned", err)
		}
		if _, err := tx.Begin(ctx); err != nil {
			t.Errorf("Begin = %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Begin/0", "Begin/1", "Commit/0"}; !slices.Equal(f.methods(), want) {
		t.Fatalf("calls = %v, want %v", f.methods(), want)
	}
}

func TestDetach(t *testing.T) {
	t.Parallel()
	db, _ := newFakeDB(t)
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		d := db.Detach(ctx)
		if _, ok := db.Tx(d); ok {
			t.Error("Tx(Detach(ctx)) = true")
		}
		if _, ok := db.Executor(d).(*pgxpool.Pool); !ok {
			t.Error("Executor(Detach(ctx)) is not the pool")
		}
		ran := false
		db.AfterCommit(d, func(context.Context) { ran = true })
		if !ran {
			t.Error("AfterCommit on a detached ctx did not run immediately")
		}
		return nil
	})
}

func TestExecutorAfterDoReturned(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	db, _ := newFakeDB(t, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	var leaked context.Context
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		leaked = ctx //nolint:fatcontext // тест проверяет утёкший контекст
		return nil
	})
	called := false
	err := db.Do(leaked, func(context.Context) error {
		called = true
		return nil
	})
	if !errors.Is(err, ErrTxDone) || called {
		t.Fatalf("Do on leaked ctx = %v (fn called %v), want ErrTxDone", err, called)
	}
	ran := false
	db.AfterCommit(leaked, func(context.Context) { ran = true })
	if ran || !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("AfterCommit on finished tx: ran %v, log %q; want dropped with an error record", ran, logs.String())
	}
}

func TestTwoDBsIndependentContexts(t *testing.T) {
	t.Parallel()
	db1, _ := newFakeDB(t)
	db2, f2 := newFakeDB(t)
	_ = db1.Do(t.Context(), func(ctx context.Context) error {
		if _, ok := db2.Tx(ctx); ok {
			t.Error("db2 sees db1's transaction")
		}
		return db2.Do(ctx, func(context.Context) error { return nil })
	})
	if want := []string{"Begin/0", "Commit/0"}; !slices.Equal(f2.methods(), want) {
		t.Fatalf("db2 calls = %v, want its own transaction", f2.methods())
	}
}
