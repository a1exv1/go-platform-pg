//go:build integration

package pgtest_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	pg "github.com/a1exv1/go-platform-pg"
	"github.com/a1exv1/go-platform-pg/pgtest"
)

var srv *pgtest.Server

func TestMain(m *testing.M) {
	ctx := context.Background()
	var err error
	srv, err = pgtest.Start(ctx, pgtest.WithMigrate(func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "CREATE TABLE items (id int)")
		return err
	}))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	if err := srv.Close(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func connect(t *testing.T, cfg pg.Config) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), fmt.Sprintf("host=%s port=%d dbname=%s user=%s password=%s sslmode=disable",
		cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password.Value()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestConfigIsolated(t *testing.T) {
	t.Parallel()
	for i := range 2 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			conn := connect(t, srv.Config(t))
			if _, err := conn.Exec(t.Context(), "INSERT INTO items VALUES ($1)", i); err != nil {
				t.Fatal(err)
			}
			var ids []int
			rows, _ := conn.Query(t.Context(), "SELECT id FROM items")
			ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
			if err != nil {
				t.Fatal(err)
			}
			if len(ids) != 1 || ids[0] != i {
				t.Fatalf("items = %v, want only %d", ids, i)
			}
		})
	}
}

func TestDatabaseDroppedOnCleanup(t *testing.T) {
	t.Parallel()
	var name string
	t.Run("inner", func(t *testing.T) {
		name = srv.Config(t).Database
	})
	admin := connect(t, srv.AdminConfig())
	var n int
	if err := admin.QueryRow(t.Context(), "SELECT count(*) FROM pg_database WHERE datname = $1", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("database %s still exists after cleanup", name)
	}
}

func TestDBStartedAndStopped(t *testing.T) {
	t.Parallel()
	db := srv.DB(t)
	if err := db.Pool().Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateError(t *testing.T) {
	t.Parallel()
	errMigrate := errors.New("bad migration")
	s, err := pgtest.Start(t.Context(), pgtest.WithMigrate(func(context.Context, *pgx.Conn) error { return errMigrate }))
	if !errors.Is(err, errMigrate) || s != nil {
		t.Fatalf("Start = %v, %v; want migration error and nil server", s, err)
	}
}

// TestAdminIgnoresLibpqEnv: служебное соединение pgtest не читает PG*:
// каждая переменная ниже сама по себе сорвала бы подключение.
func TestAdminIgnoresLibpqEnv(t *testing.T) {
	for k, v := range map[string]string{
		"PGTARGETSESSIONATTRS": "standby",
		"PGCHANNELBINDING":     "require",
		"PGREQUIREAUTH":        "md5",
		"PGOPTIONS":            "-c default_transaction_read_only=on",
		"PGSSLCERTMODE":        "require",
	} {
		t.Setenv(k, v)
	}
	cfg := srv.Config(t)
	if cfg.Database == "" {
		t.Fatal("empty database name")
	}
}
