package pg

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/a1exv1/go-platform-core/config"
	"github.com/a1exv1/go-platform-core/health"
	"github.com/a1exv1/go-platform-core/lifecycle"
)

var (
	_ lifecycle.Component = (*DB)(nil)
	_ health.Checker      = (*DB)(nil)
)

// testConfig указывает на порт без слушателя: New не ходит в сеть, а
// попытка соединения быстро получает отказ.
func testConfig() Config {
	return Config{Host: "127.0.0.1", Port: 1, Database: "x", User: "u", Password: config.NewSecret("s3cr3t"), SSLMode: "disable"}
}

func TestNewNoNetwork(t *testing.T) {
	t.Parallel()
	db, err := New(testConfig())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if db.Pool() == nil {
		t.Fatal("Pool() is nil")
	}
	if err := db.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := db.Stop(t.Context()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestNewValidates(t *testing.T) {
	t.Parallel()
	noUser := testConfig()
	noUser.User = ""
	if _, err := New(noUser); err == nil || !strings.Contains(err.Error(), "User") {
		t.Fatalf("New without User = %v, want error naming User", err)
	}
	db, err := New(noUser, WithCredentials(func(context.Context) (Credentials, error) { return Credentials{User: "u"}, nil }))
	if err != nil {
		t.Fatalf("New without User but with credentials: %v", err)
	}
	_ = db.Stop(t.Context())
	bad := testConfig()
	bad.Database = ""
	if _, err := New(bad); err == nil || !strings.Contains(err.Error(), "Database") {
		t.Fatalf("New with invalid Config = %v, want Validate error", err)
	}
}

func TestStartFailsAndClosesPool(t *testing.T) {
	t.Parallel()
	db, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = db.Start(ctx)
	if err == nil || !strings.HasPrefix(err.Error(), "pg: ping:") {
		t.Fatalf("Start = %v, want pg: ping error", err)
	}
	if strings.Contains(err.Error(), "s3cr3t") {
		t.Fatal("Start error contains the password")
	}
	if _, err := db.Pool().Acquire(ctx); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Acquire after failed Start = %v, want closed pool", err)
	}
}

func TestCheckReportsLastConnectError(t *testing.T) {
	t.Parallel()
	db, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	db.pinger = fakePinger{}
	if err := db.Check(t.Context()); err != nil {
		t.Fatalf("Check = %v, want nil", err)
	}
	errX := errors.New("vault is down")
	db.conn.recordConnect(t.Context(), nil)
	db.conn.recordConnect(t.Context(), errX)
	err = db.Check(t.Context())
	if !errors.Is(err, errX) || !strings.Contains(err.Error(), "last connection attempt failed") {
		t.Fatalf("Check = %v, want last connection attempt failed wrapping errX", err)
	}
	db.conn.recordConnect(t.Context(), nil)
	if err := db.Check(t.Context()); err != nil {
		t.Fatalf("Check after recovery = %v, want nil", err)
	}
	pingErr := errors.New("ping failed")
	db.pinger = fakePinger{err: pingErr}
	if err := db.Check(t.Context()); !errors.Is(err, pingErr) {
		t.Fatalf("Check = %v, want ping error", err)
	}
}

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

// TestAfterConnectDropsTxOp: если BEGIN открывает новое соединение, запросы
// AfterConnect не должны получать в трейсере метку BEGIN.
func TestAfterConnectDropsTxOp(t *testing.T) {
	t.Parallel()
	got := "unset"
	db, err := New(testConfig(), WithLogger(slog.New(slog.DiscardHandler)),
		WithPoolConfig(func(pc *pgxpool.Config) {
			pc.AfterConnect = func(ctx context.Context, _ *pgx.Conn) error {
				got = txOpFrom(ctx)
				return nil
			}
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(context.Background()) })
	if err := db.Pool().Config().AfterConnect(withTxOp(t.Context(), "BEGIN"), nil); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("txOpFrom in AfterConnect = %q, want empty", got)
	}
}
