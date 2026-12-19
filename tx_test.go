package pg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDoCommitsAndRunsHooks(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var got []string
	var hookCtxErr error
	err := db.Do(ctx, func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) {
			got = append(got, fmt.Sprintf("h1 after %v", f.methods()))
		})
		db.AfterCommit(ctx, func(hctx context.Context) {
			got = append(got, "h2")
			hookCtxErr = hctx.Err()
		})
		cancel()
		return nil
	})
	if err != nil {
		t.Fatalf("Do = %v", err)
	}
	if want := []string{"Begin/0", "Commit/0"}; !slices.Equal(f.methods(), want) {
		t.Fatalf("calls = %v, want %v", f.methods(), want)
	}
	if want := []string{"h1 after [Begin/0 Commit/0]", "h2"}; !slices.Equal(got, want) {
		t.Fatalf("hooks = %v, want %v", got, want)
	}
	if hookCtxErr != nil {
		t.Fatalf("hook ctx is cancelled: %v", hookCtxErr)
	}
}

func TestDoRollbackOnError(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	errA, errB := errors.New("fn failed"), errors.New("rollback failed")
	f.rollbackErr = errB
	hookRan := false
	err := db.Do(t.Context(), func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) { hookRan = true })
		return errA
	})
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Fatalf("Do = %v, want both fn and rollback errors", err)
	}
	if want := []string{"Begin/0", "Rollback/0"}; !slices.Equal(f.methods(), want) {
		t.Fatalf("calls = %v, want %v", f.methods(), want)
	}
	if hookRan {
		t.Fatal("hook ran after rollback")
	}
}

func TestDoReturnsFnErrorUnchanged(t *testing.T) {
	t.Parallel()
	db, _ := newFakeDB(t)
	errA := errors.New("fn failed")
	if err := db.Do(t.Context(), func(context.Context) error { return errA }); err != errA { //nolint:errorlint // проверяется тождество
		t.Fatalf("Do = %v, want fn error itself when rollback succeeds", err)
	}
}

func TestDoRollbackOnPanic(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	defer func() {
		if r := recover(); r != "boom" {
			t.Fatalf("recovered %v, want boom", r)
		}
		if want := []string{"Begin/0", "Rollback/0"}; !slices.Equal(f.methods(), want) {
			t.Fatalf("calls = %v, want %v", f.methods(), want)
		}
	}()
	_ = db.Do(t.Context(), func(context.Context) error { panic("boom") })
}

func TestFinishUsesUncancelledContext(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%v", fail), func(t *testing.T) {
			t.Parallel()
			db, f := newFakeDB(t, WithTxFinishTimeout(3*time.Second))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			before := time.Now()
			_ = db.Do(ctx, func(context.Context) error {
				cancel()
				if fail {
					return errors.New("fn failed")
				}
				return nil
			})
			c := f.last()
			if want := map[bool]string{false: "Commit", true: "Rollback"}[fail]; c.method != want {
				t.Fatalf("last call = %s, want %s", c.method, want)
			}
			if c.ctxErr != nil {
				t.Fatalf("finish ctx cancelled: %v", c.ctxErr)
			}
			if !c.hasDeadline || c.deadline.Sub(before) > 3*time.Second+time.Second {
				t.Fatalf("finish deadline = %v (set %v), want within finish timeout", c.deadline, c.hasDeadline)
			}
		})
	}
}

func TestNestedJoins(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	innerCalled := false
	err := db.Do(t.Context(), func(ctx context.Context) error {
		return db.Do(ctx, func(context.Context) error {
			innerCalled = true
			return nil
		})
	})
	if err != nil || !innerCalled {
		t.Fatalf("Do = %v, inner called %v", err, innerCalled)
	}
	if want := []string{"Begin/0", "Commit/0"}; !slices.Equal(f.methods(), want) {
		t.Fatalf("calls = %v, want %v", f.methods(), want)
	}
}

func TestNestedOptionsConflict(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		outer, inner []TxOption
		conflict     bool
	}{
		{"outer unset, inner serializable", nil, []TxOption{TxIsolation(pgx.Serializable)}, true},
		{"repeatable read, inner serializable", []TxOption{TxIsolation(pgx.RepeatableRead)}, []TxOption{TxIsolation(pgx.Serializable)}, true},
		{"serializable, inner read committed", []TxOption{TxIsolation(pgx.Serializable)}, []TxOption{TxIsolation(pgx.ReadCommitted)}, false},
		{"equal levels", []TxOption{TxIsolation(pgx.RepeatableRead)}, []TxOption{TxIsolation(pgx.RepeatableRead)}, false},
		{"read only, inner none", []TxOption{TxReadOnly()}, nil, false},
		{"read write, inner read only", nil, []TxOption{TxReadOnly()}, false},
		{"savepoint conflict", nil, []TxOption{TxSavepoint(), TxIsolation(pgx.Serializable)}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db, _ := newFakeDB(t)
			innerCalled := false
			var innerErr error
			_ = db.Transactor(tt.outer...).Do(t.Context(), func(ctx context.Context) error {
				innerErr = db.Transactor(tt.inner...).Do(ctx, func(context.Context) error {
					innerCalled = true
					return nil
				})
				return nil
			})
			if got := errors.Is(innerErr, ErrTxOptionsConflict); got != tt.conflict {
				t.Fatalf("inner Do = %v, want conflict %v", innerErr, tt.conflict)
			}
			if innerCalled == tt.conflict {
				t.Fatalf("inner fn called = %v with conflict %v", innerCalled, tt.conflict)
			}
		})
	}
}

func TestTransactorBeginOptions(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	_ = db.Transactor(TxIsolation(pgx.Serializable), TxReadOnly()).Do(t.Context(), func(context.Context) error { return nil })
	_ = db.Transactor(TxSavepoint()).Do(t.Context(), func(context.Context) error { return nil })
	want := []pgx.TxOptions{{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly}, {}}
	if !slices.Equal(f.begins, want) {
		t.Fatalf("BEGIN options = %+v, want %+v", f.begins, want)
	}
	if want := []string{"Begin/0", "Commit/0", "Begin/0", "Commit/0"}; !slices.Equal(f.methods(), want) {
		t.Fatalf("top-level savepoint must be a plain transaction: %v", f.methods())
	}
}

func TestSavepoint(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	sp := db.Transactor(TxSavepoint())
	errA := errors.New("savepoint work failed")
	var hooks []string
	err := db.Do(t.Context(), func(ctx context.Context) error {
		if err := sp.Do(ctx, func(ctx context.Context) error {
			db.AfterCommit(ctx, func(context.Context) { hooks = append(hooks, "sp-failed") })
			return errA
		}); !errors.Is(err, errA) {
			t.Errorf("savepoint Do = %v, want errA", err)
		}
		if err := sp.Do(ctx, func(ctx context.Context) error {
			db.AfterCommit(ctx, func(context.Context) { hooks = append(hooks, "sp-ok") })
			return nil
		}); err != nil {
			t.Errorf("savepoint Do = %v", err)
		}
		db.AfterCommit(ctx, func(context.Context) { hooks = append(hooks, "outer") })
		return nil
	})
	if err != nil {
		t.Fatalf("Do = %v", err)
	}
	want := []string{"Begin/0", "Begin/1", "Rollback/1", "Begin/1", "Commit/1", "Commit/0"}
	if !slices.Equal(f.methods(), want) {
		t.Fatalf("calls = %v, want %v", f.methods(), want)
	}
	if want := []string{"sp-ok", "outer"}; !slices.Equal(hooks, want) {
		t.Fatalf("hooks = %v, want %v", hooks, want)
	}
}

func TestHooksDroppedOnSavepointRollback(t *testing.T) {
	t.Parallel()
	db, _ := newFakeDB(t)
	ran := false
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		_ = db.Transactor(TxSavepoint()).Do(ctx, func(ctx context.Context) error {
			// Вложенное присоединение регистрирует хук у текущего savepoint.
			_ = db.Do(ctx, func(ctx context.Context) error {
				db.AfterCommit(ctx, func(context.Context) { ran = true })
				return nil
			})
			return errors.New("roll back the savepoint")
		})
		return nil
	})
	if ran {
		t.Fatal("hook from a rolled back savepoint ran")
	}
}

func TestSavepointPanicRollsBackSavepoint(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	func() {
		defer func() { _ = recover() }()
		_ = db.Do(t.Context(), func(ctx context.Context) error {
			return db.Transactor(TxSavepoint()).Do(ctx, func(context.Context) error { panic("boom") })
		})
	}()
	if want := []string{"Begin/0", "Begin/1", "Rollback/1", "Rollback/0"}; !slices.Equal(f.methods(), want) {
		t.Fatalf("calls = %v, want %v", f.methods(), want)
	}
}

func TestTxOpMarks(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	sp := db.Transactor(TxSavepoint())
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		_ = sp.Do(ctx, func(context.Context) error { return errors.New("x") })
		_ = sp.Do(ctx, func(context.Context) error { return nil })
		return nil
	})
	_ = db.Do(t.Context(), func(context.Context) error { return errors.New("x") })
	want := []string{"BEGIN", "SAVEPOINT", "ROLLBACK TO SAVEPOINT", "SAVEPOINT", "RELEASE SAVEPOINT", "COMMIT", "BEGIN", "ROLLBACK"}
	if !slices.Equal(f.ops(), want) {
		t.Fatalf("ops = %v, want %v", f.ops(), want)
	}
	if got := txOpFrom(t.Context()); got != "" {
		t.Fatalf("txOpFrom(plain ctx) = %q, want empty", got)
	}
}

func TestRetry(t *testing.T) {
	t.Parallel()
	t.Run("retries serialization and deadlock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			db, f := newFakeDB(t)
			codes := []string{"40001", "40P01"}
			var times []time.Time
			hooks := 0
			err := db.Transactor(TxRetry(3)).Do(t.Context(), func(ctx context.Context) error {
				times = append(times, time.Now())
				db.AfterCommit(ctx, func(context.Context) { hooks++ })
				if n := len(times); n <= len(codes) {
					return fmt.Errorf("query: %w", &pgconn.PgError{Code: codes[n-1]})
				}
				return nil
			})
			if err != nil {
				t.Fatalf("Do = %v", err)
			}
			if len(times) != 3 || hooks != 1 {
				t.Fatalf("attempts = %d, hooks = %d, want 3 and 1", len(times), hooks)
			}
			want := []string{"Begin/0", "Rollback/0", "Begin/0", "Rollback/0", "Begin/0", "Commit/0"}
			if !slices.Equal(f.methods(), want) {
				t.Fatalf("calls = %v, want %v", f.methods(), want)
			}
			if d := times[1].Sub(times[0]); d < 5*time.Millisecond || d > 15*time.Millisecond {
				t.Fatalf("first pause = %v, want 10ms ± 50%%", d)
			}
			if d := times[2].Sub(times[1]); d < 10*time.Millisecond || d > 30*time.Millisecond {
				t.Fatalf("second pause = %v, want 20ms ± 50%%", d)
			}
		})
	})
	t.Run("gives up after attempts", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			db, _ := newFakeDB(t)
			calls := 0
			err := db.Transactor(TxRetry(2)).Do(t.Context(), func(context.Context) error {
				calls++
				return &pgconn.PgError{Code: "40001"}
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || calls != 2 {
				t.Fatalf("Do = %v after %d calls, want PgError after 2", err, calls)
			}
		})
	})
	t.Run("cancel during pause", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			db, _ := newFakeDB(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			err := db.Transactor(TxRetry(5)).Do(ctx, func(context.Context) error {
				calls++
				time.AfterFunc(time.Millisecond, cancel)
				return &pgconn.PgError{Code: "40001"}
			})
			if !errors.Is(err, context.Canceled) || calls != 1 {
				t.Fatalf("Do = %v after %d calls, want context.Canceled after 1", err, calls)
			}
		})
	})
	t.Run("other codes are not retried", func(t *testing.T) {
		db, _ := newFakeDB(t)
		calls := 0
		_ = db.Transactor(TxRetry(3)).Do(t.Context(), func(context.Context) error {
			calls++
			return &pgconn.PgError{Code: "23505"}
		})
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})
	t.Run("TxRetry(0) panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		TxRetry(0)
	})
}

func TestRetryIgnoredWhenNested(t *testing.T) {
	t.Parallel()
	db, _ := newFakeDB(t)
	calls := 0
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		return db.Transactor(TxRetry(3)).Do(ctx, func(context.Context) error {
			calls++
			return &pgconn.PgError{Code: "40001"}
		})
	})
	if calls != 1 {
		t.Fatalf("nested calls = %d, want 1", calls)
	}
}

func TestTxOptionsPanic(t *testing.T) {
	t.Parallel()
	for name, fn := range map[string]func(){
		"TxIsolation empty":   func() { TxIsolation("") },
		"TxIsolation unknown": func() { TxIsolation("snapshot") },
		"TxRetry negative":    func() { TxRetry(-1) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			fn()
		})
	}
}

func TestCommitRollbackStateError(t *testing.T) {
	t.Parallel()
	db, f := newFakeDB(t)
	f.commitErr = pgx.ErrTxCommitRollback
	ran := false
	err := db.Do(t.Context(), func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) { ran = true })
		return nil
	})
	if !errors.Is(err, pgx.ErrTxCommitRollback) || ran {
		t.Fatalf("Do = %v, hook ran %v; want ErrTxCommitRollback and no hook", err, ran)
	}
}

func TestHookPanicLoggedAndOthersRun(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	db, _ := newFakeDB(t, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	ran := false
	err := db.Do(t.Context(), func(ctx context.Context) error {
		db.AfterCommit(ctx, func(context.Context) { panic("hook boom") })
		db.AfterCommit(ctx, func(context.Context) { ran = true })
		return nil
	})
	if err != nil || !ran {
		t.Fatalf("Do = %v, second hook ran %v", err, ran)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "pg: after-commit hook panicked") {
		t.Fatalf("log = %q, want error record", logs.String())
	}
}

func TestAfterCommitOutsideTxRunsNow(t *testing.T) {
	t.Parallel()
	db, _ := newFakeDB(t)
	ran := false
	db.AfterCommit(t.Context(), func(context.Context) { ran = true })
	if !ran {
		t.Fatal("hook outside a transaction did not run")
	}
}

func TestAfterCommitInsideHookRunsImmediately(t *testing.T) {
	t.Parallel()
	db, _ := newFakeDB(t)
	innerRan := false
	_ = db.Do(t.Context(), func(ctx context.Context) error {
		db.AfterCommit(ctx, func(hctx context.Context) {
			db.AfterCommit(hctx, func(context.Context) { innerRan = true })
			if !innerRan {
				t.Error("AfterCommit inside a hook did not run immediately")
			}
		})
		return nil
	})
	if !innerRan {
		t.Fatal("inner hook never ran")
	}
}
