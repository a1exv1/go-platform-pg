//go:build integration

package pg_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/a1exv1/go-platform-core/config"
	"github.com/a1exv1/go-platform-core/lifecycle"

	pg "github.com/a1exv1/go-platform-pg"
)

// itemsRepo — адаптер на коде в стиле sqlc (sqlc_integration_test.go).
type itemsRepo struct{ db *pg.DB }

func (r itemsRepo) Insert(ctx context.Context, id int64) error {
	return NewQueries(r.db.Executor(ctx)).InsertItem(ctx, int32(id), 0) //nolint:gosec // id примера мал
}

// lifecycleSetup готовит роль сервиса с паролем p1 и таблицу в базе
// суперпользователя контейнера; возвращает конфиг сервиса и пул
// администратора. Повторный запуск (-count) не мешает.
func lifecycleSetup(ctx context.Context) (pg.Config, *pg.DB, error) {
	adminCfg := srv.AdminConfig()
	adminDB, err := pg.New(adminCfg, pg.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		return pg.Config{}, nil, err
	}
	exec := func(sql string) error {
		_, err := adminDB.Pool().Exec(ctx, sql)
		return err
	}
	for _, sql := range []string{
		"DO $$ BEGIN CREATE ROLE lifecycle_app LOGIN; EXCEPTION WHEN duplicate_object THEN NULL; END $$",
		"ALTER ROLE lifecycle_app PASSWORD 'p1'",
		"CREATE TABLE IF NOT EXISTS items (id int PRIMARY KEY, v int NOT NULL DEFAULT 0)",
		"TRUNCATE items",
		"GRANT SELECT, INSERT, UPDATE ON items TO lifecycle_app",
	} {
		if err := exec(sql); err != nil {
			_ = adminDB.Stop(ctx)
			return pg.Config{}, nil, err
		}
	}
	cfg := adminCfg
	cfg.User = "lifecycle_app"
	cfg.Password = config.Secret{}
	return cfg, adminDB, nil
}

// Полный цикл сервиса: запуск в lifecycle.App, транзакция через порт use
// case с хуком после фиксации, смена пароля через поставщика, остановка
// по сигналу (здесь — отмена контекста).
func Example_serviceLifecycle() {
	ctx := context.Background()
	cfg, adminDB, err := lifecycleSetup(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = adminDB.Stop(ctx) }()

	// Поставщик учётных данных: в сервисе — хранилище секретов.
	var password atomic.Value
	password.Store("p1")
	db, err := pg.New(cfg,
		pg.WithLogger(slog.New(slog.DiscardHandler)),
		pg.WithCredentials(func(context.Context) (pg.Credentials, error) {
			return pg.Credentials{Password: config.NewSecret(password.Load().(string))}, nil
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	uc := PlaceOrder{Tx: db, Orders: itemsRepo{db: db}}

	runCtx, signal := context.WithCancel(ctx)
	scenario := func() {
		defer signal()
		err := uc.Tx.Do(runCtx, func(ctx context.Context) error {
			db.AfterCommit(ctx, func(context.Context) { fmt.Println("committed") })
			return uc.Orders.Insert(ctx, 1)
		})
		if err != nil {
			fmt.Println(err)
			return
		}
		// Хранилище выдало новый пароль; старые соединения закрываются
		// (в сервисе — по MaxConnLifetime), новые открываются с ним.
		if _, err := adminDB.Pool().Exec(ctx, "ALTER ROLE lifecycle_app PASSWORD 'p2'"); err != nil {
			fmt.Println(err)
			return
		}
		password.Store("p2")
		db.Pool().Reset()
		if err := uc.Run(runCtx, 2); err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println("rotated")
	}

	app := lifecycle.New(
		lifecycle.WithLogger(slog.New(slog.DiscardHandler)),
		lifecycle.OnStarted(func() {
			fmt.Println("started")
			go scenario()
		}),
	)
	app.Add("postgres", db)
	if err := app.Run(runCtx); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("stopped")
	// Output:
	// started
	// committed
	// rotated
	// stopped
}
