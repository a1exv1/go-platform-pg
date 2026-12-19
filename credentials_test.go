package pg

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/a1exv1/go-platform-core/config"
)

func TestStaticPasswordSetPerConnect(t *testing.T) {
	t.Parallel()
	db, err := New(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	cc := db.Pool().Config().ConnConfig.Copy()
	if err := db.Pool().Config().BeforeConnect(t.Context(), cc); err != nil {
		t.Fatal(err)
	}
	if cc.Password != "s3cr3t" || cc.User != "u" {
		t.Fatalf("user/password = %q/%q, want u/s3cr3t", cc.User, cc.Password)
	}
}

func TestCredentialsCalledPerConnect(t *testing.T) {
	t.Parallel()
	calls := 0
	db, err := New(testConfig(), WithCredentials(func(context.Context) (Credentials, error) {
		calls++
		if calls == 1 {
			return Credentials{User: "rotated", Password: config.NewSecret("p1")}, nil
		}
		return Credentials{Password: config.NewSecret("p2")}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	before := db.Pool().Config().BeforeConnect
	first, second := db.Pool().Config().ConnConfig.Copy(), db.Pool().Config().ConnConfig.Copy()
	if err := before(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := before(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	if first.User != "rotated" || first.Password != "p1" {
		t.Fatalf("first = %q/%q, want rotated/p1", first.User, first.Password)
	}
	if second.User != "u" || second.Password != "p2" {
		t.Fatalf("second = %q/%q, want Config.User u and p2", second.User, second.Password)
	}
}

func TestCredentialsEmptyUser(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.User = ""
	db, err := New(cfg, WithCredentials(func(context.Context) (Credentials, error) { return Credentials{}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	err = db.Pool().Config().BeforeConnect(t.Context(), db.Pool().Config().ConnConfig.Copy())
	if err == nil || !strings.Contains(err.Error(), "user") {
		t.Fatalf("BeforeConnect = %v, want empty user error", err)
	}
}

func TestCredentialsErrorNoSecret(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	errVault := errors.New("vault: permission denied")
	db, err := New(testConfig(),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		WithCredentials(func(context.Context) (Credentials, error) { return Credentials{}, errVault }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	err = db.Pool().Config().BeforeConnect(t.Context(), db.Pool().Config().ConnConfig.Copy())
	if !errors.Is(err, errVault) || !strings.HasPrefix(err.Error(), "pg: credentials:") {
		t.Fatalf("BeforeConnect = %v, want pg: credentials wrapping provider error", err)
	}
	if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(logs.String(), "s3cr3t") {
		t.Fatal("password leaked into error or log")
	}
	if !errors.Is(db.conn.lastErr(), errVault) {
		t.Fatalf("lastErr = %v, want provider error", db.conn.lastErr())
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("want one warning on state change, got %d:\n%s", n, logs.String())
	}
	_ = db.Pool().Config().BeforeConnect(t.Context(), db.Pool().Config().ConnConfig.Copy())
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("repeated failure must not log again, got %d warnings", n)
	}
}

func TestWithPoolConfigComposesHooks(t *testing.T) {
	t.Parallel()
	var order []string
	userTracer := &recordingTracer{}
	db, err := New(testConfig(), WithPoolConfig(func(c *pgxpool.Config) {
		c.BeforeConnect = func(_ context.Context, cc *pgx.ConnConfig) error {
			order = append(order, "user-before:"+cc.Password)
			return nil
		}
		c.AfterConnect = func(context.Context, *pgx.Conn) error {
			order = append(order, "user-after")
			return nil
		}
		c.ConnConfig.Tracer = userTracer
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(t.Context()) })
	pc := db.Pool().Config()
	if err := pc.BeforeConnect(t.Context(), pc.ConnConfig.Copy()); err != nil {
		t.Fatal(err)
	}
	// Пароль уже поставлен модульным хуком к моменту пользовательского.
	if len(order) != 1 || order[0] != "user-before:s3cr3t" {
		t.Fatalf("order = %v, want module hook first", order)
	}
	if err := pc.AfterConnect(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[1] != "user-after" {
		t.Fatalf("order = %v, want user AfterConnect called", order)
	}
	mt, ok := pc.ConnConfig.Tracer.(*multitracer.Tracer)
	if !ok {
		t.Fatalf("Tracer = %T, want *multitracer.Tracer", pc.ConnConfig.Tracer)
	}
	if len(mt.QueryTracers) != 2 || mt.QueryTracers[1] != userTracer {
		t.Fatalf("QueryTracers = %v, want module tracer then user tracer", mt.QueryTracers)
	}
}

type recordingTracer struct{ called bool }

func (*recordingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (r *recordingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	r.called = true
}

// Одна неудачная попытка при пополнении пула не должна держать Check в
// ошибке, пока пул не откроет следующее соединение (до MaxConnLifetime):
// ошибка устаревает через 2×HealthCheckPeriod без новых неудач.
func TestConnErrorExpires(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	s := &connState{log: slog.New(slog.DiscardHandler), ttl: 2 * time.Minute, now: func() time.Time { return now }}
	errVault := errors.New("vault: permission denied")
	s.recordConnect(t.Context(), errVault)
	now = now.Add(time.Minute)
	if !errors.Is(s.lastErr(), errVault) {
		t.Fatalf("lastErr within ttl = %v, want provider error", s.lastErr())
	}
	s.recordConnect(t.Context(), errVault) // новая неудача продлевает ошибку
	now = now.Add(90 * time.Second)
	if !errors.Is(s.lastErr(), errVault) {
		t.Fatalf("lastErr after a repeated failure = %v, want provider error", s.lastErr())
	}
	now = now.Add(time.Minute)
	if err := s.lastErr(); err != nil {
		t.Fatalf("lastErr after ttl = %v, want nil", err)
	}
}
