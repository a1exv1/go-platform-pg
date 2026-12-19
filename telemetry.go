package pg

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/a1exv1/go-platform-pg/internal/querymeta"
)

const (
	instrumentationName = "github.com/a1exv1/go-platform-pg"
	maxQueryText        = 2048
	defaultPort16       = 5432
)

// telemetry — трейсер pgx модуля: спаны и метрики по semantic conventions
// БД, учёт попыток соединения.
type telemetry struct {
	db        *DB
	tracer    trace.Tracer
	queryText bool
	namespace string
	base      []attribute.KeyValue // общие атрибуты спанов и метрики операций
	poolAttr  attribute.KeyValue
	spanOpts  []trace.SpanStartOption // общий срез: без аллокации на запрос
	slow      time.Duration           // порог медленного запроса; 0 — выключено
	log       *slog.Logger

	m instruments
}

// acquiredKey — ключ PgConn.CustomData: время, когда соединение взяли из
// пула. Значение живёт вместе с соединением, поэтому угнанное (Hijack, LISTEN)
// соединение не оставляет состояния в трейсере.
const acquiredKey = "go-platform-pg.acquired"

var (
	_ pgx.QueryTracer       = (*telemetry)(nil)
	_ pgx.BatchTracer       = (*telemetry)(nil)
	_ pgx.CopyFromTracer    = (*telemetry)(nil)
	_ pgx.ConnectTracer     = (*telemetry)(nil)
	_ pgxpool.AcquireTracer = (*telemetry)(nil)
	_ pgxpool.ReleaseTracer = (*telemetry)(nil)
	_ retryRecorder         = (*telemetry)(nil)
)

func newTelemetry(db *DB) (*telemetry, error) {
	c := db.cfg
	ns := namespace(c.Database, c.SearchPath)
	base := []attribute.KeyValue{
		semconv.DBSystemNamePostgreSQL,
		semconv.DBNamespace(ns),
		semconv.ServerAddress(c.Host),
	}
	if c.Port != defaultPort16 {
		base = append(base, semconv.ServerPort(int(c.Port)))
	}
	t := &telemetry{
		db:        db,
		tracer:    db.opts.tp.Tracer(instrumentationName),
		queryText: db.opts.queryText,
		namespace: ns,
		base:      base,
		poolAttr:  semconv.DBClientConnectionPoolName(db.opts.name),
		spanOpts:  []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindClient)},
		slow:      c.SlowQueryThreshold,
		log:       db.opts.logger,
	}
	m, err := newInstruments(db.opts.mp.Meter(instrumentationName))
	if err != nil {
		return nil, err
	}
	t.m = m
	return t, nil
}

// namespace — db.namespace: база и, если задан search_path, первая схема.
func namespace(database, searchPath string) string {
	first, _, _ := strings.Cut(searchPath, ",")
	first = strings.Trim(strings.TrimSpace(first), `"`)
	if first == "" {
		return database
	}
	return database + "|" + first
}

// opCtx — контекст операции: несёт спан (в родительском контексте),
// время начала и атрибуты метрики.
type opCtx struct {
	context.Context
	start   time.Time
	summary string
	op      string
	label   string // имя операции для лога медленных запросов
}

type opCtxKey struct{}

func (c *opCtx) Value(key any) any {
	if key == (opCtxKey{}) {
		return c
	}
	return c.Context.Value(key)
}

func opFrom(ctx context.Context) *opCtx {
	c, _ := ctx.Value(opCtxKey{}).(*opCtx)
	return c
}

// start открывает спан операции. Атрибуты ставятся, только если спан
// записывается: с noop-провайдером путь запроса не аллоцирует лишнего.
func (t *telemetry) start(ctx context.Context, summary, op, collection, text string, batchSize int) context.Context {
	label := summary
	switch {
	case label != "":
	case op != "" && collection != "":
		label = op + " " + collection
	case op != "":
		label = op
	}
	name := label
	if name == "" {
		name = t.namespace
	}
	ctx, span := t.tracer.Start(ctx, name, t.spanOpts...)
	if span.IsRecording() {
		attrs := make([]attribute.KeyValue, 0, len(t.base)+5)
		attrs = append(attrs, t.base...)
		if summary != "" {
			attrs = append(attrs, semconv.DBQuerySummary(summary))
		}
		if op != "" {
			attrs = append(attrs, semconv.DBOperationName(op))
		}
		if collection != "" {
			attrs = append(attrs, semconv.DBCollectionName(collection))
		}
		if batchSize > 1 {
			attrs = append(attrs, semconv.DBOperationBatchSize(batchSize))
		}
		if t.queryText && text != "" {
			attrs = append(attrs, semconv.DBQueryText(truncate(text, maxQueryText)))
		}
		span.SetAttributes(attrs...)
	}
	return &opCtx{Context: ctx, start: time.Now(), summary: summary, op: op, label: label}
}

// end закрывает спан операции и пишет длительность.
func (t *telemetry) end(ctx context.Context, err error) {
	c := opFrom(ctx)
	if c == nil {
		return
	}
	d := time.Since(c.start)
	span := trace.SpanFromContext(ctx)
	status, errType := errorAttrs(err)
	if err != nil && span.IsRecording() {
		attrs := []attribute.KeyValue{semconv.ErrorTypeKey.String(errType)}
		if status != "" {
			attrs = append(attrs, semconv.DBResponseStatusCode(status))
		}
		span.SetAttributes(attrs...)
		span.SetStatus(codes.Error, t.statusDescription(err, status, errType))
	}
	span.End()
	t.recordDuration(ctx, d, c, status, errType)
	if t.slow > 0 && d > t.slow {
		t.slowQuery(ctx, c.label, d)
	}
}

// statusDescription — описание статуса спана. Текст ошибок Postgres и pgx
// может содержать значения параметров, поэтому без WithQueryText в спан
// идёт только код: SQLSTATE или тип ошибки.
func (t *telemetry) statusDescription(err error, status, errType string) string {
	switch {
	case t.queryText:
		return err.Error()
	case status != "":
		return "SQLSTATE " + status
	default:
		return errType
	}
}

// slowQuery пишет медленный запрос в лог: имя, длительность и порог, без
// текста и параметров.
func (t *telemetry) slowQuery(ctx context.Context, name string, d time.Duration) {
	if name == "" {
		name = "unnamed"
	}
	t.log.LogAttrs(ctx, slog.LevelWarn, "pg: slow query",
		slog.String("name", t.db.opts.name),
		slog.String("query", name),
		slog.Duration("duration", d),
		slog.Duration("threshold", t.slow),
	)
}

func (t *telemetry) recordDuration(ctx context.Context, d time.Duration, c *opCtx, status, errType string) {
	if !t.m.duration.Enabled(ctx) {
		return
	}
	attrs := make([]attribute.KeyValue, 0, len(t.base)+4)
	attrs = append(attrs, t.base...)
	if c.summary != "" {
		attrs = append(attrs, semconv.DBQuerySummary(c.summary))
	}
	if c.op != "" {
		attrs = append(attrs, semconv.DBOperationName(c.op))
	}
	if status != "" {
		attrs = append(attrs, semconv.DBResponseStatusCode(status))
	}
	if errType != "" {
		attrs = append(attrs, semconv.ErrorTypeKey.String(errType))
	}
	t.m.duration.Record(ctx, d.Seconds(), metric.WithAttributes(attrs...))
}

// errorAttrs возвращает SQLSTATE и error.type ошибки.
func errorAttrs(err error) (status, errType string) {
	if err == nil {
		return "", ""
	}
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr):
		return pgErr.Code, pgErr.Code
	case errors.Is(err, context.Canceled):
		return "", "context.Canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "", "context.DeadlineExceeded"
	default:
		return "", semconv.ErrorTypeOther.Value.AsString()
	}
}

// truncate обрезает s до n байт, не разрывая руну UTF-8.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// TraceQueryStart — pgx.QueryTracer.
func (t *telemetry) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return t.start(ctx, querymeta.Name(data.SQL), txOpFrom(ctx), "", data.SQL, 0)
}

// TraceQueryEnd — pgx.QueryTracer.
func (t *telemetry) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	t.end(ctx, data.Err)
}

// TraceBatchStart — pgx.BatchTracer.
func (t *telemetry) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var qs []*pgx.QueuedQuery
	if data.Batch != nil {
		qs = data.Batch.QueuedQueries
	}
	return t.start(ctx, batchSummary(qs), "", "", "", len(qs))
}

// batchSummary — "BATCH <имя>", если имя у всех запросов одно, иначе "BATCH".
func batchSummary(qs []*pgx.QueuedQuery) string {
	name := ""
	for i, q := range qs {
		n := querymeta.Name(q.SQL)
		if n == "" || (i > 0 && n != name) {
			return "BATCH"
		}
		name = n
	}
	if name == "" {
		return "BATCH"
	}
	return "BATCH " + name
}

// TraceBatchQuery — pgx.BatchTracer; запросы batch отдельных спанов не получают.
func (*telemetry) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

// TraceBatchEnd — pgx.BatchTracer.
func (t *telemetry) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	t.end(ctx, data.Err)
}

// TraceCopyFromStart — pgx.CopyFromTracer.
func (t *telemetry) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return t.start(ctx, "", "COPY", strings.Join(data.TableName, "."), "", 0)
}

// TraceCopyFromEnd — pgx.CopyFromTracer.
func (t *telemetry) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	t.end(ctx, data.Err)
}

type connectStartKey struct{}

// TraceConnectStart — pgx.ConnectTracer.
func (*telemetry) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return context.WithValue(ctx, connectStartKey{}, time.Now())
}

// TraceConnectEnd — pgx.ConnectTracer: время создания соединения и
// состояние попыток для Check.
func (t *telemetry) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	if data.Err != nil {
		t.db.conn.recordConnect(ctx, data.Err)
		return
	}
	if start, ok := ctx.Value(connectStartKey{}).(time.Time); ok {
		t.m.createTime.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(t.poolAttr))
	}
}

type acquireStartKey struct{}

// TraceAcquireStart — pgxpool.AcquireTracer.
func (t *telemetry) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	t.m.pending.Add(ctx, 1, metric.WithAttributes(t.poolAttr))
	return context.WithValue(ctx, acquireStartKey{}, time.Now())
}

// TraceAcquireEnd — pgxpool.AcquireTracer.
func (t *telemetry) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	now := time.Now()
	attrs := metric.WithAttributes(t.poolAttr)
	t.m.pending.Add(ctx, -1, attrs)
	if start, ok := ctx.Value(acquireStartKey{}).(time.Time); ok {
		t.m.waitTime.Record(ctx, now.Sub(start).Seconds(), attrs)
	}
	if errors.Is(data.Err, context.DeadlineExceeded) {
		t.m.timeouts.Add(ctx, 1, attrs)
	}
	if data.Err == nil && data.Conn != nil && data.Conn.PgConn() != nil {
		data.Conn.PgConn().CustomData()[acquiredKey] = now
	}
}

// TraceRelease — pgxpool.ReleaseTracer.
func (t *telemetry) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if data.Conn == nil || data.Conn.PgConn() == nil {
		return
	}
	custom := data.Conn.PgConn().CustomData()
	start, ok := custom[acquiredKey].(time.Time)
	if !ok {
		return
	}
	delete(custom, acquiredKey)
	t.m.useTime.Record(context.Background(), time.Since(start).Seconds(), metric.WithAttributes(t.poolAttr))
}

// recordRetry — счётчик повторов транзакций.
func (t *telemetry) recordRetry(ctx context.Context, code string) {
	t.m.retries.Add(ctx, 1, metric.WithAttributes(t.poolAttr, semconv.DBResponseStatusCode(code)))
}
