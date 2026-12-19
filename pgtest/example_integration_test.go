//go:build integration

package pgtest_test

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/a1exv1/go-platform-pg/pgtest"
)

// Один контейнер на пакет запускается в TestMain; каждый тест получает
// свою базу из мигрированного шаблона через srv.Config(t) или srv.DB(t).
func ExampleStart() {
	ctx := context.Background()
	s, err := pgtest.Start(ctx, pgtest.WithMigrate(func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "CREATE TABLE orders (id bigint PRIMARY KEY)")
		return err
	}))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = s.Close(ctx) }()
	fmt.Println(s.AdminConfig().Database)
	// Output: postgres
}
