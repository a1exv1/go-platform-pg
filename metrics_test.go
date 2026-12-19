package pg

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func (e telemetryEnv) collect(t *testing.T) map[string]metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := e.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = m
		}
	}
	return out
}

func setAttrs(s attribute.Set) map[string]string { return attrsOf(s.ToSlice()) }

// sumPoints возвращает точки суммы int64 по значению атрибута key.
func sumPoints(t *testing.T, m metricdata.Metrics, key string) map[string]int64 {
	t.Helper()
	sum, ok := m.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("%s: data %T, want Sum[int64]", m.Name, m.Data)
	}
	out := map[string]int64{}
	for _, p := range sum.DataPoints {
		a := setAttrs(p.Attributes)
		if a["db.client.connection.pool.name"] != "orders" {
			t.Errorf("%s: pool.name = %q, want orders", m.Name, a["db.client.connection.pool.name"])
		}
		out[a[key]] += p.Value
	}
	return out
}

func histCount(t *testing.T, m metricdata.Metrics) uint64 {
	t.Helper()
	h, ok := m.Data.(metricdata.Histogram[float64])
	if !ok {
		t.Fatalf("%s: data %T, want Histogram[float64]", m.Name, m.Data)
	}
	var n uint64
	for _, p := range h.DataPoints {
		n += p.Count
	}
	return n
}

func TestOperationDurationMetric(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig(), WithQueryText())
	e.query(t.Context(), "-- name: GetOrder :one\nSELECT 1", &pgconn.PgError{Code: "23505"})
	m, ok := e.collect(t)["db.client.operation.duration"]
	if !ok {
		t.Fatal("db.client.operation.duration not recorded")
	}
	if m.Unit != "s" {
		t.Fatalf("unit = %q, want s", m.Unit)
	}
	h := m.Data.(metricdata.Histogram[float64])
	p := h.DataPoints[0]
	want := []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	if !slices.Equal(p.Bounds, want) {
		t.Fatalf("bounds = %v, want %v", p.Bounds, want)
	}
	wantAttrs(t, setAttrs(p.Attributes), map[string]string{
		"db.system.name":          "postgresql",
		"db.namespace":            "app",
		"db.query.summary":        "GetOrder",
		"db.response.status_code": "23505",
		"error.type":              "23505",
		"server.address":          "db.local",
	}, "db.query.text")
}

func TestPoolMetrics(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig(), WithName("orders"))
	tel, pool := e.db.tel, e.db.Pool()

	// Создание соединения.
	cctx := tel.TraceConnectStart(t.Context(), pgx.TraceConnectStartData{})
	tel.TraceConnectEnd(cctx, pgx.TraceConnectEndData{})

	// Ожидание: одно в очереди, затем одно с таймаутом.
	actx := tel.TraceAcquireStart(t.Context(), pool, pgxpool.TraceAcquireStartData{})
	if got := sumPoints(t, e.collect(t)["db.client.connection.pending_requests"], ""); got[""] != 1 {
		t.Fatalf("pending_requests during acquire = %v, want 1", got)
	}
	conn := &pgx.Conn{}
	tel.TraceAcquireEnd(actx, pool, pgxpool.TraceAcquireEndData{Conn: conn})
	tel.TraceRelease(pool, pgxpool.TraceReleaseData{Conn: conn})
	tctx := tel.TraceAcquireStart(t.Context(), pool, pgxpool.TraceAcquireStartData{})
	tel.TraceAcquireEnd(tctx, pool, pgxpool.TraceAcquireEndData{Err: context.DeadlineExceeded})

	ms := e.collect(t)
	if got := sumPoints(t, ms["db.client.connection.pending_requests"], ""); got[""] != 0 {
		t.Errorf("pending_requests after acquire = %v, want 0", got)
	}
	if got := sumPoints(t, ms["db.client.connection.timeouts"], ""); got[""] != 1 {
		t.Errorf("timeouts = %v, want 1", got)
	}
	for name, want := range map[string]uint64{
		"db.client.connection.create_time": 1,
		"db.client.connection.wait_time":   2,
		"db.client.connection.use_time":    1,
	} {
		m, ok := ms[name]
		if !ok {
			t.Errorf("%s not recorded", name)
			continue
		}
		if got := histCount(t, m); got != want || m.Unit != "s" {
			t.Errorf("%s: count %d unit %q, want %d s", name, got, m.Unit, want)
		}
	}
	if got := sumPoints(t, ms["db.client.connection.count"], "db.client.connection.state"); got["idle"] != 0 || got["used"] != 0 || len(got) != 2 {
		t.Errorf("connection.count = %v, want idle 0 and used 0", got)
	}
	if got := sumPoints(t, ms["db.client.connection.limit"], ""); got[""] != 7 {
		t.Errorf("connection.limit = %v, want 7", got)
	}
	if got := sumPoints(t, ms["db.client.connection.idle.min"], ""); got[""] != 0 {
		t.Errorf("connection.idle.min = %v, want 0", got)
	}
}

func TestPoolMetricsUnregisteredOnStop(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig())
	if err := e.db.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if m, ok := e.collect(t)["db.client.connection.count"]; ok {
		if sum := m.Data.(metricdata.Sum[int64]); len(sum.DataPoints) != 0 {
			t.Fatalf("connection.count still observed after Stop: %v", sum.DataPoints)
		}
	}
}

func TestRetryCounter(t *testing.T) {
	t.Parallel()
	e := newTelemetryEnv(t, telemetryConfig(), WithName("orders"))
	e.db.retries.recordRetry(t.Context(), "40001")
	got := sumPoints(t, e.collect(t)["platform.pg.tx.retries"], "db.response.status_code")
	if got["40001"] != 1 {
		t.Fatalf("platform.pg.tx.retries = %v, want 40001: 1", got)
	}
}
