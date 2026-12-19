package pg

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOptionsPanic(t *testing.T) {
	t.Parallel()
	tests := map[string]func(){
		"WithName empty":               func() { WithName("") },
		"WithCredentials nil":          func() { WithCredentials(nil) },
		"WithTypes empty name":         func() { WithTypes("ok", "") },
		"WithTxFinishTimeout zero":     func() { WithTxFinishTimeout(0) },
		"WithTxFinishTimeout negative": func() { WithTxFinishTimeout(-time.Second) },
		"WithPoolConfig nil":           func() { WithPoolConfig(nil) },
	}
	for name, fn := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			fn()
		})
	}
}

func TestNilOptionsMeanDefault(t *testing.T) {
	t.Parallel()
	db, err := New(testConfig(), WithLogger(nil), WithTracerProvider(nil), WithMeterProvider(nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	if db.opts.logger == nil || db.opts.tp == nil || db.opts.mp == nil {
		t.Fatal("nil options must fall back to defaults")
	}
}

func TestOptionDefaults(t *testing.T) {
	t.Parallel()
	db, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	if db.Name() != "postgres" {
		t.Fatalf("Name() = %q, want postgres", db.Name())
	}
	if db.opts.finishTimeout != 10*time.Second {
		t.Fatalf("finishTimeout = %v, want 10s", db.opts.finishTimeout)
	}
	if db.opts.queryText {
		t.Fatal("query text must be off by default")
	}
}

func TestWithPoolConfigApplied(t *testing.T) {
	t.Parallel()
	db, err := New(testConfig(), WithPoolConfig(func(c *pgxpool.Config) { c.MaxConns = 42 }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	if got := db.Pool().Config().MaxConns; got != 42 {
		t.Fatalf("MaxConns = %d, want 42", got)
	}
}
