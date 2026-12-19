//go:build integration

package pg_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/a1exv1/go-platform-core/config"

	pg "github.com/a1exv1/go-platform-pg"
)

var roleSeq atomic.Int32

// createRole создаёт роль с уникальным именем: роли общие на кластер.
func createRole(t *testing.T, prefix, password string) string {
	t.Helper()
	name := fmt.Sprintf("%s_%d", prefix, roleSeq.Add(1))
	admin(t, "postgres", "CREATE ROLE "+name+" LOGIN PASSWORD "+quoteLiteral(password))
	return name
}

func TestCredentialRotation(t *testing.T) {
	t.Parallel()
	role := createRole(t, "app_rotation", "p1")
	var password atomic.Value
	password.Store("p1")
	var calls atomic.Int32
	cfg := srv.Config(t)
	cfg.User = role
	cfg.Password = config.Secret{}
	cfg.MaxConnLifetime = 2 * time.Second
	cfg.MaxConnLifetimeJitter = -1
	cfg.MinConns = 1
	cfg.HealthCheckPeriod = 250 * time.Millisecond
	db := startDB(t, cfg, pg.WithCredentials(func(context.Context) (pg.Credentials, error) {
		calls.Add(1)
		return pg.Credentials{Password: config.NewSecret(password.Load().(string))}, nil
	}))

	old, err := db.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var oldPID uint32
	if err := old.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&oldPID); err != nil {
		t.Fatal(err)
	}

	admin(t, "postgres", "ALTER ROLE "+role+" PASSWORD 'p2'")
	password.Store("p2")
	var changed time.Time
	if err := old.QueryRow(t.Context(), "SELECT now()").Scan(&changed); err != nil {
		t.Fatalf("old connection stopped working after the password change: %v", err)
	}

	// Пул мог заранее открыть соединения со старым паролем (MinConns):
	// берём и держим соединения, пока пул не откроет новое.
	var held []*pgxpool.Conn
	opened := false
	for range 4 {
		c, err := db.Pool().Acquire(t.Context())
		if err != nil {
			t.Fatalf("new connection with the rotated password: %v", err)
		}
		held = append(held, c)
		var start time.Time
		if err := c.QueryRow(t.Context(), "SELECT backend_start FROM pg_stat_activity WHERE pid = pg_backend_pid()").Scan(&start); err != nil {
			t.Fatal(err)
		}
		if start.After(changed) {
			opened = true
			break
		}
	}
	if !opened {
		t.Fatal("pool did not open a connection after the password change")
	}
	old.Release()
	for _, c := range held {
		c.Release()
	}

	monitor := startDB(t, srv.AdminConfig())
	eventually(t, 15*time.Second, func() bool {
		var stale, total int
		err := monitor.Pool().QueryRow(t.Context(),
			"SELECT count(*) FILTER (WHERE backend_start <= $2 OR pid = $3), count(*) FROM pg_stat_activity WHERE usename = $1",
			role, changed, oldPID).Scan(&stale, &total)
		return err == nil && stale == 0 && total >= 1
	})
	if calls.Load() < 2 {
		t.Fatalf("provider called %d times, want per connection", calls.Load())
	}
}

func TestCredentialProviderFailureVisible(t *testing.T) {
	t.Parallel()
	const secret = "vault-secret-value"
	role := createRole(t, "app_failure", secret)
	var failing atomic.Bool
	errVault := errors.New("vault unavailable")
	log, logs := bufLogger()
	cfg := srv.Config(t)
	cfg.User = role
	cfg.Password = config.Secret{}
	db := startDB(t, cfg, pg.WithLogger(log), pg.WithCredentials(func(context.Context) (pg.Credentials, error) {
		if failing.Load() {
			return pg.Credentials{}, errVault
		}
		return pg.Credentials{Password: config.NewSecret(secret)}, nil
	}))

	failing.Store(true)
	held, err := db.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err = db.Pool().Acquire(ctx)
	if !errors.Is(err, errVault) || !strings.Contains(err.Error(), "pg: credentials:") {
		t.Fatalf("Acquire = %v, want pg: credentials error", err)
	}
	held.Release()
	checkErr := db.Check(t.Context())
	if !errors.Is(checkErr, errVault) || !strings.Contains(checkErr.Error(), "last connection attempt failed") {
		t.Fatalf("Check = %v, want last connection attempt failed", checkErr)
	}
	if n := strings.Count(logs.String(), "pg: new connections are failing"); n != 1 {
		t.Fatalf("failure log records = %d, want 1:\n%s", n, logs.String())
	}
	for _, s := range []string{err.Error(), checkErr.Error(), logs.String()} {
		if strings.Contains(s, secret) {
			t.Fatalf("secret leaked: %s", s)
		}
	}
}

func TestPasswordSpecialChars(t *testing.T) {
	t.Parallel()
	const password = `p@ss/w'o\rd =x`
	role := createRole(t, "app_special", password)
	cfg := srv.Config(t)
	cfg.User = role
	cfg.Password = config.NewSecret(password)
	db := startDB(t, cfg)
	if err := db.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
}
