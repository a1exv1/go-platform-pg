package pg

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	retryBaseDelay = 10 * time.Millisecond
	retryMaxDelay  = 500 * time.Millisecond
)

// isoRank — порядок уровней изоляции для проверки вложенных вызовов.
var isoRank = map[pgx.TxIsoLevel]int{
	pgx.ReadUncommitted: 1,
	pgx.ReadCommitted:   2,
	pgx.RepeatableRead:  3,
	pgx.Serializable:    4,
}

// TxOption настраивает [Transactor].
type TxOption func(*txOptions)

type txOptions struct {
	iso       pgx.TxIsoLevel // пусто — умолчание сервера
	readOnly  bool
	savepoint bool
	attempts  int // 0 — без повтора
}

// TxIsolation задаёт уровень изоляции. Неизвестный уровень — паника.
func TxIsolation(level pgx.TxIsoLevel) TxOption {
	if _, ok := isoRank[level]; !ok {
		panic(fmt.Sprintf("pg: TxIsolation: unknown isolation level %q", level))
	}
	return func(o *txOptions) { o.iso = level }
}

// TxReadOnly открывает транзакцию только для чтения. Внутри read-write
// транзакции вложенный вызов с этой опцией присоединяется к ней: не писать
// — обязанность fn.
func TxReadOnly() TxOption {
	return func(o *txOptions) { o.readOnly = true }
}

// TxSavepoint во вложенном вызове открывает SAVEPOINT: ошибка или паника
// fn откатывает только его, а хуки, зарегистрированные внутри, отбрасываются.
// На верхнем уровне — обычная транзакция.
func TxSavepoint() TxOption {
	return func(o *txOptions) { o.savepoint = true }
}

// TxRetry повторяет транзакцию целиком при SQLSTATE 40001
// (serialization_failure) и 40P01 (deadlock_detected), всего не больше
// attempts попыток, с экспоненциальной паузой (10ms, 20ms, … до 500ms) и
// разбросом. Действует только на верхнем уровне. fn обязан быть
// повторяемым. attempts < 1 — паника.
func TxRetry(attempts int) TxOption {
	if attempts < 1 {
		panic("pg: TxRetry: attempts must be at least 1")
	}
	return func(o *txOptions) { o.attempts = attempts }
}

// Transactor — исполнитель транзакций с опциями, заданными при сборке.
// Его метод Do удовлетворяет тому же порту use case, что и [DB.Do].
type Transactor struct {
	db   *DB
	opts txOptions
}

// Transactor возвращает исполнитель транзакций с опциями.
func (db *DB) Transactor(opts ...TxOption) *Transactor {
	t := &Transactor{db: db}
	for _, o := range opts {
		o(&t.opts)
	}
	return t
}

// Do выполняет fn в транзакции с опциями исполнителя; см. [DB.Do].
func (t *Transactor) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	return t.db.do(ctx, t.opts, fn)
}

// Do выполняет fn в транзакции из контекста или в новой.
//
// Без транзакции этого DB в контексте Do открывает её, передаёт fn
// контекст с ней и фиксирует, если fn вернул nil; затем выполняет хуки
// [DB.AfterCommit]. Ошибка fn откатывает транзакцию (ошибка отката
// присоединяется), паника — откатывает и пробрасывается. COMMIT и
// ROLLBACK выполняются на контексте без отмены с таймаутом
// [WithTxFinishTimeout]: работа, сделанная до отмены ctx, фиксируется.
//
// С открытой транзакцией в контексте Do присоединяется к ней и не
// фиксирует: ошибка fn возвращается вызывающему, и если тот её проглотит,
// записи fn будут зафиксированы. Контекст, переживший Do, даёт
// [ErrTxDone].
func (db *DB) Do(ctx context.Context, fn func(ctx context.Context) error) error {
	return db.do(ctx, txOptions{}, fn)
}

func (db *DB) do(ctx context.Context, o txOptions, fn func(ctx context.Context) error) error {
	st := db.state(ctx)
	switch {
	case st == nil:
		return db.doRoot(ctx, o, fn)
	case st.done.Load():
		return ErrTxDone
	case !compatible(st.opts, o):
		return ErrTxOptionsConflict
	case o.savepoint:
		return db.doSavepoint(ctx, st, fn)
	default:
		return fn(ctx)
	}
}

// compatible сообщает, можно ли выполнить вложенный вызов с опциями inner
// внутри транзакции с опциями outer. Незаданная опция — нет требования.
func compatible(outer, inner txOptions) bool {
	if inner.iso == "" {
		return true
	}
	return outer.iso != "" && isoRank[outer.iso] >= isoRank[inner.iso]
}

func (db *DB) doRoot(ctx context.Context, o txOptions, fn func(ctx context.Context) error) error {
	attempts := max(o.attempts, 1)
	for n := 1; ; n++ {
		err := db.attempt(ctx, o, fn)
		if err == nil || n >= attempts || !retryable(err) {
			return err
		}
		db.retries.recordRetry(ctx)
		if werr := wait(ctx, backoff(n)); werr != nil {
			return errors.Join(err, werr)
		}
	}
}

// attempt выполняет одну попытку корневой транзакции.
func (db *DB) attempt(ctx context.Context, o txOptions, fn func(ctx context.Context) error) error {
	tOpts := pgx.TxOptions{IsoLevel: o.iso}
	if o.readOnly {
		tOpts.AccessMode = pgx.ReadOnly
	}
	native, err := db.begin(withTxOp(ctx, "BEGIN"), tOpts)
	if err != nil {
		return fmt.Errorf("pg: begin: %w", err)
	}
	st := &txState{native: native, owned: &ownedTx{Tx: native}, opts: o, hooks: &hookFrame{}}
	err = db.runInTx(ctx, st, fn, "COMMIT", "ROLLBACK")
	if err != nil {
		return err
	}
	db.runHooks(context.WithoutCancel(ctx), st.hooks.take())
	return nil
}

// doSavepoint выполняет fn в savepoint внутри транзакции st.
func (db *DB) doSavepoint(ctx context.Context, parent *txState, fn func(ctx context.Context) error) error {
	native, err := parent.native.Begin(withTxOp(ctx, "SAVEPOINT"))
	if err != nil {
		return fmt.Errorf("pg: savepoint: %w", err)
	}
	st := &txState{native: native, owned: &ownedTx{Tx: native}, opts: parent.opts, hooks: &hookFrame{}}
	if err := db.runInTx(ctx, st, fn, "RELEASE SAVEPOINT", "ROLLBACK TO SAVEPOINT"); err != nil {
		return err
	}
	parent.hooks.add(st.hooks.take()...)
	return nil
}

// runInTx вызывает fn с контекстом, несущим st, и завершает транзакцию:
// commitOp при успехе, rollbackOp при ошибке или панике fn.
func (db *DB) runInTx(ctx context.Context, st *txState, fn func(ctx context.Context) error, commitOp, rollbackOp string) (err error) {
	defer st.done.Store(true)
	panicked := true
	defer func() {
		if panicked {
			_ = db.finish(ctx, st.native.Rollback, rollbackOp)
		}
	}()
	err = fn(context.WithValue(ctx, ctxKey{db}, st))
	panicked = false

	if err != nil {
		if rbErr := db.finish(ctx, st.native.Rollback, rollbackOp); rbErr != nil {
			return errors.Join(err, fmt.Errorf("pg: %s: %w", lower(rollbackOp), rbErr))
		}
		return err
	}
	if err := db.finish(ctx, st.native.Commit, commitOp); err != nil {
		return fmt.Errorf("pg: %s: %w", lower(commitOp), err)
	}
	return nil
}

// finish выполняет COMMIT или ROLLBACK на контексте без отмены с
// таймаутом: откат с отменённым контекстом уничтожает соединение.
func (db *DB) finish(ctx context.Context, f func(context.Context) error, op string) error {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), db.opts.finishTimeout)
	defer cancel()
	return f(withTxOp(fctx, op))
}

// retryable сообщает, есть ли в цепочке ошибки SQLSTATE, при котором
// транзакцию можно повторить.
func retryable(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "40001" || pgErr.Code == "40P01"
}

// backoff — пауза перед повтором n (с 1): min(10ms·2^(n-1), 500ms) с
// разбросом ±50%.
func backoff(n int) time.Duration {
	d := retryMaxDelay
	if n <= 6 { // 10ms·2^6 > 500ms
		d = min(retryBaseDelay<<(n-1), retryMaxDelay)
	}
	return time.Duration(float64(d) * (0.5 + rand.Float64())) //nolint:gosec // разброс паузы, не криптография
}

// wait ждёт d или отмены ctx.
func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("pg: retry wait: %w", ctx.Err())
	}
}

func lower(op string) string {
	switch op {
	case "COMMIT":
		return "commit"
	case "ROLLBACK":
		return "rollback"
	case "RELEASE SAVEPOINT":
		return "release savepoint"
	default:
		return "rollback to savepoint"
	}
}

// retryRecorder считает повторы транзакций; задача метрик подставляет
// счётчик platform.pg.tx.retries.
type retryRecorder interface {
	recordRetry(ctx context.Context)
}

type noopRetries struct{}

func (noopRetries) recordRetry(context.Context) {}
