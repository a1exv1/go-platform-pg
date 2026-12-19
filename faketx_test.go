package pg

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// txCall — вызов метода фейковой транзакции.
type txCall struct {
	method      string // Begin, Commit, Rollback
	depth       int    // 0 — корневая транзакция, 1+ — savepoint
	op          string // метка txOpFrom(ctx)
	ctxErr      error
	deadline    time.Time
	hasDeadline bool
}

// fakeTxs записывает вызовы всех транзакций одного DB.
type fakeTxs struct {
	mu          sync.Mutex
	calls       []txCall
	begins      []pgx.TxOptions
	commitErr   error // ошибка Commit корневой транзакции
	rollbackErr error // ошибка Rollback корневой транзакции
}

func (f *fakeTxs) record(ctx context.Context, method string, depth int) {
	dl, ok := ctx.Deadline()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, txCall{method, depth, txOpFrom(ctx), ctx.Err(), dl, ok})
}

// methods возвращает вызовы как "Method/depth".
func (f *fakeTxs) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = fmt.Sprintf("%s/%d", c.method, c.depth)
	}
	return out
}

func (f *fakeTxs) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.op
	}
	return out
}

func (f *fakeTxs) last() txCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

// fakeTx встраивает pgx.Tx: методы, которые тест не задал, паникуют.
type fakeTx struct {
	pgx.Tx
	f     *fakeTxs
	depth int
}

func (t *fakeTx) Begin(ctx context.Context) (pgx.Tx, error) {
	t.f.record(ctx, "Begin", t.depth+1)
	return &fakeTx{f: t.f, depth: t.depth + 1}, nil
}

func (t *fakeTx) Commit(ctx context.Context) error {
	t.f.record(ctx, "Commit", t.depth)
	if t.depth == 0 {
		return t.f.commitErr
	}
	return nil
}

func (t *fakeTx) Rollback(ctx context.Context) error {
	t.f.record(ctx, "Rollback", t.depth)
	if t.depth == 0 {
		return t.f.rollbackErr
	}
	return nil
}

// newFakeDB создаёт DB, у которого BEGIN выдаёт фейковые транзакции.
func newFakeDB(t *testing.T, opts ...Option) (*DB, *fakeTxs) {
	t.Helper()
	opts = append([]Option{WithLogger(slog.New(slog.DiscardHandler))}, opts...)
	db, err := New(testConfig(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(context.Background()) })
	f := &fakeTxs{}
	db.begin = func(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
		f.record(ctx, "Begin", 0)
		f.mu.Lock()
		f.begins = append(f.begins, o)
		f.mu.Unlock()
		return &fakeTx{f: f}, nil
	}
	return db, f
}
