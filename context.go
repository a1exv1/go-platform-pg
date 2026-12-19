package pg

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrTxOptionsConflict — опции вложенного вызова Do несовместимы с
	// внешней транзакцией; fn не вызывается.
	ErrTxOptionsConflict = errors.New("pg: nested transaction options conflict with the outer transaction")
	// ErrTxDone — в контексте транзакция, которая уже завершена: контекст
	// из Do пережил вызов Do.
	ErrTxDone = errors.New("pg: transaction in context is already finished")
	// ErrTxOwned — Commit и Rollback транзакции из контекста запрещены:
	// фиксацией владеет Do.
	ErrTxOwned = errors.New("pg: transaction is owned by Do: commit and rollback are not allowed")
)

// Executor — множество методов sqlc DBTX для pgx/v5 со всеми вариантами
// (:copyfrom, :batch*). Ему удовлетворяют *pgxpool.Pool и pgx.Tx.
type Executor interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// ctxKey — ключ транзакции в контексте. Ключ свой у каждого DB:
// транзакции двух пулов не смешиваются.
type ctxKey struct{ db *DB }

// txState — транзакция (или savepoint) в контексте.
type txState struct {
	native pgx.Tx    // родная транзакция или savepoint
	owned  *ownedTx  // её обёртка для Executor и Tx
	opts   txOptions // действующие опции корневой транзакции
	hooks  *hookFrame
	done   atomic.Bool
}

// hookFrame — хуки корневой транзакции или одного savepoint.
type hookFrame struct {
	mu    sync.Mutex
	hooks []func(context.Context)
}

func (f *hookFrame) add(fn ...func(context.Context)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hooks = append(f.hooks, fn...)
}

func (f *hookFrame) take() []func(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hooks
	f.hooks = nil
	return h
}

// ownedTx — транзакция из контекста. Встраивает родную pgx.Tx, поэтому
// новые методы pgx проходят сами; Commit и Rollback запрещены. Begin —
// обычный savepoint pgx.
type ownedTx struct {
	pgx.Tx
}

// Commit возвращает ErrTxOwned: транзакцию фиксирует Do.
func (*ownedTx) Commit(context.Context) error { return ErrTxOwned }

// Rollback возвращает ErrTxOwned: транзакцию откатывает Do.
func (*ownedTx) Rollback(context.Context) error { return ErrTxOwned }

func (db *DB) state(ctx context.Context) *txState {
	st, _ := ctx.Value(ctxKey{db}).(*txState)
	return st
}

// Executor возвращает транзакцию этого DB из контекста или пул. Сервис
// передаёт результат в код sqlc: orders.New(db.Executor(ctx)).
func (db *DB) Executor(ctx context.Context) Executor {
	if st := db.state(ctx); st != nil {
		return st.owned
	}
	return db.pool
}

// Tx возвращает транзакцию этого DB из контекста. Нужна библиотекам,
// которые требуют pgx.Tx (например, вставка задачи в очередь в той же
// транзакции). Commit и Rollback у неё возвращают ErrTxOwned.
func (db *DB) Tx(ctx context.Context) (pgx.Tx, bool) {
	if st := db.state(ctx); st != nil {
		return st.owned, true
	}
	return nil, false
}

// AfterCommit регистрирует fn, который выполнится после успешного COMMIT
// корневой транзакции (или после RELEASE текущего savepoint и затем
// COMMIT). Вне транзакции fn выполняется сразу. Хуки выполняются
// синхронно, в порядке регистрации, с контекстом вызова Do без отмены.
// Паника хука пишется в лог, остальные хуки выполняются.
//
// Хуки не долговечны: падение процесса между COMMIT и хуком их теряет.
// Долговечная работа — outbox.
func (db *DB) AfterCommit(ctx context.Context, fn func(ctx context.Context)) {
	st := db.state(ctx)
	switch {
	case st == nil:
		db.runHooks(ctx, []func(context.Context){fn})
	case st.done.Load():
		db.opts.logger.LogAttrs(ctx, slog.LevelError, "pg: AfterCommit on a finished transaction; hook dropped",
			slog.String("name", db.opts.name))
	default:
		st.hooks.add(fn)
	}
}

// Detach возвращает контекст без транзакции и хуков этого DB. Нужен для
// работы, которая должна пережить откат (аудит), и для горутин,
// запущенных внутри Do: pgx.Tx не потокобезопасна.
func (db *DB) Detach(ctx context.Context) context.Context {
	if db.state(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{db}, (*txState)(nil))
}

// runHooks выполняет хуки; паника хука пишется в лог.
func (db *DB) runHooks(ctx context.Context, hooks []func(context.Context)) {
	for _, h := range hooks {
		db.runHook(ctx, h)
	}
}

func (db *DB) runHook(ctx context.Context, h func(context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			db.opts.logger.LogAttrs(ctx, slog.LevelError, "pg: after-commit hook panicked",
				slog.String("name", db.opts.name), slog.Any("panic", r))
		}
	}()
	h(ctx)
}

// txOpKey — метка служебной команды транзакции для трейсера.
type txOpKey struct{}

// withTxOp помечает ctx командой транзакции: BEGIN, COMMIT, ROLLBACK,
// SAVEPOINT, RELEASE SAVEPOINT, ROLLBACK TO SAVEPOINT.
func withTxOp(ctx context.Context, op string) context.Context {
	return context.WithValue(ctx, txOpKey{}, op)
}

// txOpFrom возвращает метку команды транзакции или пустую строку.
func txOpFrom(ctx context.Context) string {
	op, _ := ctx.Value(txOpKey{}).(string)
	return op
}
