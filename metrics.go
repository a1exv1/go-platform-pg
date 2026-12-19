package pg

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/dbconv"
)

// durationBounds — границы гистограмм длительности в секундах
// (рекомендация semconv для db.client.operation.duration).
var durationBounds = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type instruments struct {
	meter      metric.Meter
	duration   metric.Float64Histogram
	pending    metric.Int64UpDownCounter
	timeouts   metric.Int64Counter
	createTime metric.Float64Histogram
	waitTime   metric.Float64Histogram
	useTime    metric.Float64Histogram
	retries    metric.Int64Counter
	count      metric.Int64ObservableUpDownCounter
	limit      metric.Int64ObservableUpDownCounter
	idleMin    metric.Int64ObservableUpDownCounter
}

func newInstruments(m metric.Meter) (instruments, error) {
	bounds := metric.WithExplicitBucketBoundaries(durationBounds...)
	var (
		in   = instruments{meter: m}
		errs [11]error
	)
	var d dbconv.ClientOperationDuration
	d, errs[0] = dbconv.NewClientOperationDuration(m, bounds)
	in.duration = d.Inst()
	var p dbconv.ClientConnectionPendingRequests
	p, errs[1] = dbconv.NewClientConnectionPendingRequests(m)
	in.pending = p.Inst()
	var to dbconv.ClientConnectionTimeouts
	to, errs[2] = dbconv.NewClientConnectionTimeouts(m)
	in.timeouts = to.Inst()
	var ct dbconv.ClientConnectionCreateTime
	ct, errs[3] = dbconv.NewClientConnectionCreateTime(m, bounds)
	in.createTime = ct.Inst()
	var wt dbconv.ClientConnectionWaitTime
	wt, errs[4] = dbconv.NewClientConnectionWaitTime(m, bounds)
	in.waitTime = wt.Inst()
	var ut dbconv.ClientConnectionUseTime
	ut, errs[5] = dbconv.NewClientConnectionUseTime(m, bounds)
	in.useTime = ut.Inst()
	in.retries, errs[6] = m.Int64Counter("platform.pg.tx.retries",
		metric.WithDescription("Number of transaction retries after serialization failures and deadlocks."),
		metric.WithUnit("{retry}"))
	var cnt dbconv.ClientConnectionCountObservable
	cnt, errs[7] = dbconv.NewClientConnectionCountObservable(m)
	in.count = cnt.Inst()
	var lim dbconv.ClientConnectionLimitObservable
	lim, errs[8] = dbconv.NewClientConnectionLimitObservable(m)
	in.limit = lim.Inst()
	var im dbconv.ClientConnectionIdleMinObservable
	im, errs[9] = dbconv.NewClientConnectionIdleMinObservable(m)
	in.idleMin = im.Inst()
	for _, err := range errs {
		if err != nil {
			return instruments{}, fmt.Errorf("pg: create metrics: %w", err)
		}
	}
	return in, nil
}

// observePool регистрирует колбэк наблюдаемых метрик пула. Регистрацию
// снимает Stop.
func (t *telemetry) observePool(db *DB) (metric.Registration, error) {
	idle := metric.WithAttributes(t.poolAttr, semconv.DBClientConnectionStateIdle)
	used := metric.WithAttributes(t.poolAttr, semconv.DBClientConnectionStateUsed)
	pool := metric.WithAttributes(t.poolAttr)
	reg, err := t.m.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := db.pool.Stat()
		o.ObserveInt64(t.m.count, int64(s.IdleConns()), idle)
		o.ObserveInt64(t.m.count, int64(s.AcquiredConns()), used)
		o.ObserveInt64(t.m.limit, int64(s.MaxConns()), pool)
		o.ObserveInt64(t.m.idleMin, int64(db.pool.Config().MinIdleConns), pool)
		return nil
	}, t.m.count, t.m.limit, t.m.idleMin)
	if err != nil {
		return nil, fmt.Errorf("pg: register pool metrics: %w", err)
	}
	return reg, nil
}
