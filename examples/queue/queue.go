// Package queue — рецепт «задача в очередь в той же транзакции»: адаптер
// очереди River берёт транзакцию из контекста pg.
package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	pg "github.com/a1exv1/go-platform-pg"
)

// ErrNoTx — EnqueueReport вызван вне транзакции.
var ErrNoTx = errors.New("queue: EnqueueReport must run inside a transaction")

// ReportArgs — аргументы задачи построения отчёта.
type ReportArgs struct {
	OrderID int64 `json:"order_id"`
}

// Kind — имя вида задачи River.
func (ReportArgs) Kind() string { return "report" }

// Queue — адаптер очереди. Use case видит только свой порт
// (EnqueueReport) и не знает ни о River, ни о pgx.
type Queue struct {
	db    *pg.DB
	river *river.Client[pgx.Tx]
}

// New возвращает адаптер. Клиенту River для вставки достаточно драйвера
// без воркеров: river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{}).
func New(db *pg.DB, client *river.Client[pgx.Tx]) *Queue {
	return &Queue{db: db, river: client}
}

// EnqueueReport ставит задачу в транзакции из контекста: задача появится,
// только если транзакция зафиксирована.
func (q *Queue) EnqueueReport(ctx context.Context, orderID int64) error {
	tx, ok := q.db.Tx(ctx)
	if !ok {
		return ErrNoTx
	}
	if _, err := q.river.InsertTx(ctx, tx, ReportArgs{OrderID: orderID}, nil); err != nil {
		return fmt.Errorf("queue: insert report job: %w", err)
	}
	return nil
}
