package pg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

type telemetryEnv struct {
	db     *DB
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func telemetryConfig() Config {
	return Config{Host: "db.local", Database: "app", User: "u", SSLMode: "disable", MaxConns: 7}
}

func newTelemetryEnv(t *testing.T, cfg Config, opts ...Option) telemetryEnv {
	t.Helper()
	spans := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	opts = append([]Option{
		WithLogger(slog.New(slog.DiscardHandler)),
		WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))),
		WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))),
	}, opts...)
	db, err := New(cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(context.Background()) })
	return telemetryEnv{db: db, spans: spans, reader: reader}
}

// query проводит запрос через трейсер модуля.
func (e telemetryEnv) query(ctx context.Context, sql string, err error) {
	ctx = e.db.tel.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: sql})
	e.db.tel.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: err})
}

func (e telemetryEnv) onlySpan(t *testing.T) sdktrace.ReadOnlySpan {
	t.Helper()
	ended := e.spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(ended))
	}
	return ended[0]
}

func attrsOf(kvs []attribute.KeyValue) map[string]string {
	m := map[string]string{}
	for _, kv := range kvs {
		m[string(kv.Key)] = kv.Value.String()
	}
	return m
}

func wantAttrs(t *testing.T, got map[string]string, want map[string]string, absent ...string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("attribute %s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range absent {
		if v, ok := got[k]; ok {
			t.Errorf("attribute %s = %q, want absent", k, v)
		}
	}
}

func TestQuerySpanNamed(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig())
	e.query(t.Context(), "-- name: GetOrder :one\nSELECT * FROM orders WHERE id = $1", nil)
	s := e.onlySpan(t)
	if s.Name() != "GetOrder" || s.SpanKind() != trace.SpanKindClient {
		t.Fatalf("span = %q kind %v, want GetOrder client", s.Name(), s.SpanKind())
	}
	wantAttrs(t, attrsOf(s.Attributes()), map[string]string{
		"db.system.name":   "postgresql",
		"db.query.summary": "GetOrder",
		"db.namespace":     "app",
		"server.address":   "db.local",
	}, "server.port", "db.query.text", "db.operation.name")
}

func TestQuerySpanPort(t *testing.T) {
	t.Parallel()
	cfg := telemetryConfig()
	cfg.Port = 6432
	e := newTelemetryEnv(t, cfg)
	e.query(t.Context(), "SELECT 1", nil)
	wantAttrs(t, attrsOf(e.onlySpan(t).Attributes()), map[string]string{"server.port": "6432"})
}

func TestQuerySpanNamespaceWithSchema(t *testing.T) {
	t.Parallel()
	cfg := telemetryConfig()
	cfg.SearchPath = "orders, public"
	e := newTelemetryEnv(t, cfg)
	e.query(t.Context(), "SELECT 1", nil)
	wantAttrs(t, attrsOf(e.onlySpan(t).Attributes()), map[string]string{"db.namespace": "app|orders"})
}

func TestQuerySpanUnnamed(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig())
	e.query(t.Context(), "SELECT 1", nil)
	s := e.onlySpan(t)
	if s.Name() != "app" {
		t.Fatalf("span name = %q, want app", s.Name())
	}
	wantAttrs(t, attrsOf(s.Attributes()), nil, "db.query.summary")
}

func TestQueryTextOption(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig(), WithQueryText())
	e.query(t.Context(), "SELECT 1", nil)
	long := strings.Repeat("я", 1500) // 3000 байт, двухбайтовые руны
	e.query(t.Context(), "SELECT '"+long+"'", nil)
	ended := e.spans.Ended()
	if got := attrsOf(ended[0].Attributes())["db.query.text"]; got != "SELECT 1" {
		t.Fatalf("db.query.text = %q", got)
	}
	got := attrsOf(ended[1].Attributes())["db.query.text"]
	if len(got) > 2048 || len(got) < 2046 || !utf8.ValidString(got) {
		t.Fatalf("truncated text: %d bytes, valid UTF-8 %v", len(got), utf8.ValidString(got))
	}
}

func TestQueryError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		err       error
		status    string
		errorType string
	}{
		{"sqlstate", &pgconn.PgError{Code: "23505"}, "23505", "23505"},
		{"wrapped sqlstate", errors.Join(errors.New("x"), &pgconn.PgError{Code: "40001"}), "40001", "40001"},
		{"canceled", context.Canceled, "", "context.Canceled"},
		{"deadline", context.DeadlineExceeded, "", "context.DeadlineExceeded"},
		{"other", errors.New("conn closed"), "", "_OTHER"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newTelemetryEnv(t, telemetryConfig())
			e.query(t.Context(), "SELECT 1", tt.err)
			s := e.onlySpan(t)
			if s.Status().Code != codes.Error {
				t.Errorf("status = %v, want Error", s.Status().Code)
			}
			want := map[string]string{"error.type": tt.errorType}
			absent := []string{}
			if tt.status != "" {
				want["db.response.status_code"] = tt.status
			} else {
				absent = append(absent, "db.response.status_code")
			}
			wantAttrs(t, attrsOf(s.Attributes()), want, absent...)
		})
	}
}

func TestTxOpSpan(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig())
	e.query(withTxOp(t.Context(), "COMMIT"), "commit", nil)
	s := e.onlySpan(t)
	if s.Name() != "COMMIT" {
		t.Fatalf("span name = %q, want COMMIT", s.Name())
	}
	wantAttrs(t, attrsOf(s.Attributes()), map[string]string{"db.operation.name": "COMMIT"}, "db.query.summary")
}

func TestBatchSpan(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		sqls    []string
		span    string
		summary string
		size    string
	}{
		{"same name", []string{"-- name: GetOrder :one\nSELECT 1", "-- name: GetOrder :one\nSELECT 1"}, "BATCH GetOrder", "BATCH GetOrder", "2"},
		{"different names", []string{"-- name: GetOrder :one\nSELECT 1", "-- name: GetUser :one\nSELECT 1"}, "BATCH", "BATCH", "2"},
		{"single unnamed", []string{"SELECT 1"}, "BATCH", "BATCH", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newTelemetryEnv(t, telemetryConfig())
			b := &pgx.Batch{}
			for _, q := range tt.sqls {
				b.Queue(q)
			}
			ctx := e.db.tel.TraceBatchStart(t.Context(), nil, pgx.TraceBatchStartData{Batch: b})
			e.db.tel.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
			s := e.onlySpan(t)
			if s.Name() != tt.span {
				t.Fatalf("span name = %q, want %q", s.Name(), tt.span)
			}
			want := map[string]string{"db.query.summary": tt.summary}
			var absent []string
			if tt.size != "" {
				want["db.operation.batch.size"] = tt.size
			} else {
				absent = append(absent, "db.operation.batch.size")
			}
			wantAttrs(t, attrsOf(s.Attributes()), want, absent...)
		})
	}
}

func TestCopySpan(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig())
	ctx := e.db.tel.TraceCopyFromStart(t.Context(), nil, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"public", "orders"}})
	e.db.tel.TraceCopyFromEnd(ctx, nil, pgx.TraceCopyFromEndData{})
	s := e.onlySpan(t)
	if s.Name() != "COPY public.orders" {
		t.Fatalf("span name = %q", s.Name())
	}
	wantAttrs(t, attrsOf(s.Attributes()), map[string]string{
		"db.operation.name":  "COPY",
		"db.collection.name": "public.orders",
	}, "db.query.summary")
}

func TestNoopProvidersNoAllocsOnHotPath(t *testing.T) {
	db, err := New(telemetryConfig(),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithTracerProvider(tracenoop.NewTracerProvider()),
		WithMeterProvider(metricnoop.NewMeterProvider()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Stop(context.Background()) })
	start := pgx.TraceQueryStartData{SQL: "-- name: GetOrder :one\nSELECT 1"}
	ctx := context.Background()
	n := testing.AllocsPerRun(200, func() {
		c := db.tel.TraceQueryStart(ctx, nil, start)
		db.tel.TraceQueryEnd(c, nil, pgx.TraceQueryEndData{})
	})
	if n > 2 {
		t.Fatalf("allocs per query = %v, want ≤ 2", n)
	}
}

// Текст ошибки Postgres и pgx может содержать значения параметров
// (22P02 «invalid input syntax … "4111…"», ошибки кодирования pgx). Без
// WithQueryText в статус спана идёт только код.
func TestErrorStatusHidesValues(t *testing.T) {
	t.Parallel()
	const secret = "4111111111111111"
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"sqlstate", &pgconn.PgError{Code: "22P02", Message: `invalid input syntax for type integer: "` + secret + `"`}, "SQLSTATE 22P02"},
		{"encode", fmt.Errorf("failed to encode args[0]: unable to encode %q", secret), "_OTHER"},
		{"canceled", context.Canceled, "context.Canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newTelemetryEnv(t, telemetryConfig())
			e.query(t.Context(), "SELECT $1::int", tt.err)
			if got := e.onlySpan(t).Status().Description; got != tt.want {
				t.Fatalf("status description = %q, want %q", got, tt.want)
			}
		})
	}
	t.Run("WithQueryText keeps the message", func(t *testing.T) {
		t.Parallel()
		e := newTelemetryEnv(t, telemetryConfig(), WithQueryText())
		e.query(t.Context(), "SELECT $1::int", &pgconn.PgError{Code: "22P02", Message: secret})
		if got := e.onlySpan(t).Status().Description; !strings.Contains(got, secret) {
			t.Fatalf("status description = %q, want the full error", got)
		}
	})
}
