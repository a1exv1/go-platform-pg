package pgtest

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const defaultImage = "postgres:18-alpine"

// Option настраивает [Start].
type Option func(*options)

type options struct {
	image   string
	migrate func(ctx context.Context, conn *pgx.Conn) error
}

// WithImage задаёт образ Postgres. По умолчанию postgres:18-alpine.
// Пустая строка — паника.
func WithImage(image string) Option {
	if image == "" {
		panic("pgtest: WithImage: empty image")
	}
	return func(o *options) { o.image = image }
}

// WithMigrate задаёт миграцию шаблонной базы: fn получает соединение с
// ней. Модуль не зависит от инструмента миграций. nil — паника.
func WithMigrate(fn func(ctx context.Context, conn *pgx.Conn) error) Option {
	if fn == nil {
		panic("pgtest: WithMigrate: nil function")
	}
	return func(o *options) { o.migrate = fn }
}
