package pg

import (
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	defaultName          = "postgres"
	defaultFinishTimeout = 10 * time.Second
)

// Option настраивает [New]. Недопустимое значение опции — ошибка
// программиста: конструктор опции паникует.
type Option func(*options)

type options struct {
	logger        *slog.Logger
	tp            trace.TracerProvider
	mp            metric.MeterProvider
	name          string
	creds         CredentialsFunc
	types         []string
	queryText     bool
	finishTimeout time.Duration
	poolConfig    func(*pgxpool.Config)
}

func newOptions(opts []Option) options {
	o := options{name: defaultName, finishTimeout: defaultFinishTimeout}
	for _, opt := range opts {
		opt(&o)
	}
	if o.logger == nil {
		o.logger = slog.Default()
	}
	if o.tp == nil {
		o.tp = otel.GetTracerProvider()
	}
	if o.mp == nil {
		o.mp = otel.GetMeterProvider()
	}
	return o
}

// WithLogger задаёт логгер событий модуля. По умолчанию (и при nil) —
// slog.Default() на момент New.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) {
		if l != nil { // nil — значение по умолчанию
			o.logger = l
		}
	}
}

// WithTracerProvider задаёт провайдер трейсов. По умолчанию (и при nil) —
// otel.GetTracerProvider() на момент New.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(o *options) {
		if tp != nil { // nil — значение по умолчанию
			o.tp = tp
		}
	}
}

// WithMeterProvider задаёт провайдер метрик. По умолчанию (и при nil) —
// otel.GetMeterProvider() на момент New.
func WithMeterProvider(mp metric.MeterProvider) Option {
	return func(o *options) {
		if mp != nil { // nil — значение по умолчанию
			o.mp = mp
		}
	}
}

// WithName задаёт имя проверки здоровья и пула в метриках. По умолчанию
// "postgres". Пустое имя — паника.
func WithName(name string) Option {
	if name == "" {
		panic("pg: WithName: empty name")
	}
	return func(o *options) { o.name = name }
}

// WithCredentials задаёт поставщика учётных данных: он вызывается при
// каждом новом соединении пула. Без опции пароль берётся из
// Config.Password. nil — паника.
func WithCredentials(fn CredentialsFunc) Option {
	if fn == nil {
		panic("pg: WithCredentials: nil function")
	}
	return func(o *options) { o.creds = fn }
}

// WithTypes регистрирует пользовательские типы (enum, композитные,
// домены) по именам на каждом новом соединении. Массивы регистрируются
// по имени с префиксом подчёркивания: "_status". Пустое имя — паника.
func WithTypes(names ...string) Option {
	for _, n := range names {
		if n == "" {
			panic("pg: WithTypes: empty type name")
		}
	}
	names = append([]string(nil), names...)
	return func(o *options) { o.types = append(o.types, names...) }
}

// WithQueryText включает атрибут db.query.text в спанах. По умолчанию
// выключено: текст запроса может содержать данные.
func WithQueryText() Option {
	return func(o *options) { o.queryText = true }
}

// WithTxFinishTimeout задаёт таймаут COMMIT и ROLLBACK, которые Do
// выполняет на контексте без отмены. По умолчанию 10s. d ≤ 0 — паника.
func WithTxFinishTimeout(d time.Duration) Option {
	if d <= 0 {
		panic("pg: WithTxFinishTimeout: duration must be positive")
	}
	return func(o *options) { o.finishTimeout = d }
}

// WithPoolConfig — точка расширения: fn вызывается последней над готовым
// *pgxpool.Config (TLS, Fallbacks, PrepareConn, свои параметры). Хуки
// BeforeConnect и AfterConnect, которые задаст fn, вызываются после
// хуков модуля; Tracer объединяется с трейсером модуля через
// multitracer. nil — паника.
func WithPoolConfig(fn func(*pgxpool.Config)) Option {
	if fn == nil {
		panic("pg: WithPoolConfig: nil function")
	}
	return func(o *options) { o.poolConfig = fn }
}
