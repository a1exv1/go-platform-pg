//go:build integration

package pg_test

import (
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	pg "github.com/a1exv1/go-platform-pg"
)

// use_time пишется при возврате соединения; угнанное соединение (Hijack —
// LISTEN в River, pgxlisten) возвратом не считается и не ломает учёт.
func TestConnectionUseTime(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	db := startDB(t, srv.Config(t), pg.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))

	before := useTimeCount(t, reader)

	hijacked, err := db.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	conn := hijacked.Hijack()
	t.Cleanup(func() { _ = conn.Close(t.Context()) })

	c, err := db.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c.Release()

	if got := useTimeCount(t, reader) - before; got != 1 {
		t.Fatalf("use_time count grew by %d, want 1 (released conn only)", got)
	}
}

func useTimeCount(t *testing.T, reader *sdkmetric.ManualReader) uint64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	var count uint64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "db.client.connection.use_time" {
				continue
			}
			for _, p := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				count += p.Count
			}
		}
	}
	return count
}
