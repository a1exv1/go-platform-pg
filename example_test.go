package pg_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/a1exv1/go-platform-core/config"
	"github.com/a1exv1/go-platform-core/health"
	"github.com/a1exv1/go-platform-core/lifecycle"

	pg "github.com/a1exv1/go-platform-pg"
)

// Подключение Postgres в main: компонент в App, проверка в readiness как
// Optional — сбой хранилища секретов не выводит под из балансировки при
// живых соединениях.
func Example_service() {
	cfg := pg.Config{Host: "db", Database: "orders", User: "orders", Password: config.NewSecret("secret")}
	db, err := pg.New(cfg, pg.WithName("orders-db"))
	if err != nil {
		slog.Error("pg", "error", err)
		os.Exit(1)
	}
	app := lifecycle.New(lifecycle.ServicePreset())
	app.Add("postgres", db)
	hl := health.New()
	hl.AddReadiness(db, health.Optional())
	ctx, stop := lifecycle.NotifyContext(context.Background())
	defer stop()
	if err := app.Run(ctx); err != nil {
		slog.Error("run", "error", err)
	}
}

// Порт use case объявляет сервис; *pg.DB и *pg.Transactor ему удовлетворяют.
type Transactor interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

type OrderRepo interface {
	Insert(ctx context.Context, id int64) error
}

// PlaceOrder — use case: не импортирует pg и pgx.
type PlaceOrder struct {
	Tx     Transactor
	Orders OrderRepo
}

func (uc PlaceOrder) Run(ctx context.Context, id int64) error {
	return uc.Tx.Do(ctx, func(ctx context.Context) error {
		return uc.Orders.Insert(ctx, id)
	})
}

// Репозиторий берёт исполнитель из контекста: внутри Do — транзакцию, вне
// — пул. Код sqlc принимает его как DBTX: orders.New(db.Executor(ctx)).
type orderRepo struct{ db *pg.DB }

func (r orderRepo) Insert(ctx context.Context, id int64) error {
	_, err := r.db.Executor(ctx).Exec(ctx, "-- name: InsertOrder :exec\nINSERT INTO orders (id) VALUES ($1)", id)
	return err
}

func ExampleDB_Do() {
	var db *pg.DB // из pg.New
	uc := PlaceOrder{Tx: db, Orders: orderRepo{db: db}}
	_ = uc.Run(context.Background(), 42)
}

// Опции транзакции задаются при сборке: use case получает свой режим через
// тот же порт, не импортируя pg.
func ExampleDB_Transactor() {
	var db *pg.DB // из pg.New
	serializable := db.Transactor(pg.TxIsolation(pgx.Serializable), pg.TxRetry(5))
	uc := PlaceOrder{Tx: serializable, Orders: orderRepo{db: db}}
	_ = uc.Run(context.Background(), 42)
}

// jobInserter — то, что нужно адаптеру от клиента очереди (например, River:
// client.InsertTx).
type jobInserter interface {
	InsertTx(ctx context.Context, tx pgx.Tx, id int64) error
}

// Queue — адаптер очереди: ставит задачу в той же транзакции, что и
// запись. Commit и Rollback у транзакции из Tx возвращают pg.ErrTxOwned.
type Queue struct {
	db   *pg.DB
	jobs jobInserter
}

func (q Queue) EnqueueReport(ctx context.Context, id int64) error {
	tx, ok := q.db.Tx(ctx)
	if !ok {
		return errors.New("queue: EnqueueReport must run inside a transaction")
	}
	return q.jobs.InsertTx(ctx, tx, id)
}

func ExampleDB_Tx() {
	var (
		db    *pg.DB // из pg.New
		queue Queue
		repo  orderRepo
	)
	_ = db.Do(context.Background(), func(ctx context.Context) error {
		if err := repo.Insert(ctx, 42); err != nil {
			return err
		}
		return queue.EnqueueReport(ctx, 42)
	})
}

// Поставщик учётных данных читает файлы, которые обновляет агент
// хранилища секретов, при каждом новом соединении. MaxConnLifetime
// (по умолчанию 30m) задаёт, как быстро новый пароль доходит до всех
// соединений.
func ExampleWithCredentials() {
	creds := func(context.Context) (pg.Credentials, error) {
		files, err := config.ReadDir("/vault/secrets/orders-db")
		if err != nil {
			return pg.Credentials{}, err
		}
		return pg.Credentials{User: files["username"], Password: config.NewSecret(files["password"])}, nil
	}
	db, err := pg.New(pg.Config{Host: "db", Database: "orders"}, pg.WithCredentials(creds))
	if err != nil {
		fmt.Println(err)
		return
	}
	_ = db
}

type Order struct {
	ID     int64
	Status string
}

// Приём Update(ctx, id, fn): репозиторий открывает транзакцию, читает
// агрегат FOR UPDATE, вызывает функцию домена и сохраняет. Изнутри
// внешнего Do метод присоединяется к нему.
type orderStore struct{ db *pg.DB }

func (s orderStore) Update(ctx context.Context, id int64, fn func(o *Order) error) error {
	return s.db.Do(ctx, func(ctx context.Context) error {
		o := Order{ID: id}
		err := s.db.Executor(ctx).QueryRow(ctx,
			"-- name: GetOrderForUpdate :one\nSELECT status FROM orders WHERE id = $1 FOR UPDATE", id).Scan(&o.Status)
		if err != nil {
			return err
		}
		if err := fn(&o); err != nil {
			return err
		}
		_, err = s.db.Executor(ctx).Exec(ctx,
			"-- name: SaveOrder :exec\nUPDATE orders SET status = $2 WHERE id = $1", o.ID, o.Status)
		return err
	})
}

func Example_update() {
	var db *pg.DB // из pg.New
	store := orderStore{db: db}
	_ = store.Update(context.Background(), 42, func(o *Order) error {
		if o.Status != "new" {
			return errors.New("order is not new")
		}
		o.Status = "paid"
		return nil
	})
}
