package pg

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
)

// DB — пул соединений PostgreSQL как компонент платформы: реализует
// lifecycle.Component и health.Checker. Запросы выполняются через родной
// пул ([DB.Pool]) или через исполнитель из контекста транзакции.
type DB struct {
	pool   *pgxpool.Pool
	pinger pinger
	cfg    Config // с подставленными умолчаниями
	opts   options
	conn   *connState

	// begin открывает корневую транзакцию; в тестах подменяется.
	begin   func(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error)
	retries retryRecorder
	tel     *telemetry
	metrics metric.Registration

	closeOnce sync.Once
	closed    chan struct{}
	stopLog   sync.Once
}

// pinger — то, чем Check проверяет пул; в тестах подменяется.
type pinger interface {
	Ping(ctx context.Context) error
}

// New проверяет конфиг и создаёт пул без сетевого I/O: первое соединение
// открывает [DB.Start]. Фоновые горутины pgxpool запускаются сразу; их
// останавливает [DB.Stop].
//
// Переменные libpq не влияют на конфиг, кроме PGSERVICE и PGSERVICEFILE:
// pgx читает их сам, и при них New может вернуть ошибку, которая называет
// переменную.
//
//nolint:contextcheck // New не делает I/O; контекст pgxpool — только для фона
func New(cfg Config, opts ...Option) (*DB, error) {
	o := newOptions(opts)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.User == "" && o.creds == nil {
		return nil, errors.New("pg: User is required unless WithCredentials is set")
	}
	r := cfg.resolved()
	pc, err := poolConfig(r)
	if err != nil {
		return nil, err
	}
	db := &DB{
		cfg:    r,
		opts:   o,
		conn:   &connState{log: o.logger, ttl: 2 * r.HealthCheckPeriod, now: time.Now},
		closed: make(chan struct{}),
	}
	if db.tel, err = newTelemetry(db); err != nil {
		return nil, err
	}
	if o.poolConfig != nil {
		o.poolConfig(pc)
	}
	installHooks(pc, db)
	// pgxpool берёт из ctx только значения для фонового пополнения пула:
	// у New нет контекста вызова, и он не нужен.
	pool, err := pgxpool.NewWithConfig(context.Background(), pc)
	if err != nil {
		return nil, fmt.Errorf("pg: create pool: %w", err)
	}
	db.pool = pool
	db.pinger = pool
	db.begin = pool.BeginTx
	db.retries = db.tel
	if db.metrics, err = db.tel.observePool(db); err != nil {
		pool.Close()
		return nil, err
	}
	return db, nil
}

// installHooks ставит хуки модуля в конфиг пула. Хуки и трейсер, которые
// задала функция WithPoolConfig, вызываются после модульных.
func installHooks(pc *pgxpool.Config, db *DB) {
	userBefore, userAfter, userTracer := pc.BeforeConnect, pc.AfterConnect, pc.ConnConfig.Tracer

	pc.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		err := db.setCredentials(ctx, cc)
		if err == nil && userBefore != nil {
			err = userBefore(ctx, cc)
		}
		if err != nil {
			db.conn.recordConnect(ctx, err)
		}
		return err
	}
	pc.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		// ctx несёт значения контекста Acquire: если соединение открыл
		// BEGIN, без сброса метки запросы AfterConnect попали бы в трейсер
		// как BEGIN.
		ctx = withTxOp(ctx, "")
		err := db.loadTypes(ctx, conn)
		if err == nil && userAfter != nil {
			err = userAfter(ctx, conn)
		}
		db.conn.recordConnect(ctx, err)
		return err
	}

	var t pgx.QueryTracer = db.tel
	if userTracer != nil {
		t = multitracer.New(t, userTracer)
	}
	pc.ConnConfig.Tracer = t
}

// setCredentials ставит имя и пароль в копию ConnConfig нового соединения.
func (db *DB) setCredentials(ctx context.Context, cc *pgx.ConnConfig) error {
	if db.opts.creds == nil {
		cc.Password = db.cfg.Password.Value()
		return nil
	}
	c, err := db.opts.creds(ctx)
	if err != nil {
		return credentialsError(err)
	}
	if c.User != "" {
		cc.User = c.User
	}
	if cc.User == "" {
		return errEmptyUser
	}
	cc.Password = c.Password.Value()
	return nil
}

// Pool возвращает родной пул pgx.
func (db *DB) Pool() *pgxpool.Pool { return db.pool }

// Name — имя проверки здоровья. По умолчанию "postgres", задаётся
// [WithName].
func (db *DB) Name() string { return db.opts.name }

// Start открывает соединение и выполняет на нём Ping. При ошибке пул
// закрывается: компонент, не прошедший Start, не оставляет горутин. Если
// соединение пула кто-то держит, закрытие ждёт его возврата не дольше ctx
// и продолжается в фоне.
//
// Если SSLMode не disable, а соединение установлено без TLS (prefer
// откатился на открытый текст), Start пишет предупреждение
// "pg: connection is not encrypted".
func (db *DB) Start(ctx context.Context) error {
	began := time.Now()
	if err := db.ping(ctx); err != nil {
		db.closePool()
		select {
		case <-db.closed:
		case <-ctx.Done():
		}
		return err
	}
	db.opts.logger.LogAttrs(ctx, slog.LevelInfo, "pg: started",
		slog.String("name", db.opts.name),
		slog.String("host", db.cfg.Host),
		slog.Int("port", int(db.cfg.Port)),
		slog.String("database", db.cfg.Database),
		slog.Duration("duration", time.Since(began)),
	)
	return nil
}

// ping выполняет Ping на соединении пула и проверяет, зашифровано ли оно.
func (db *DB) ping(ctx context.Context) error {
	c, err := db.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("pg: ping: %w", err)
	}
	defer c.Release()
	if err := c.Ping(ctx); err != nil {
		return fmt.Errorf("pg: ping: %w", err)
	}
	if db.cfg.SSLMode != "disable" {
		if _, ok := c.Conn().PgConn().Conn().(*tls.Conn); !ok {
			db.opts.logger.LogAttrs(ctx, slog.LevelWarn, "pg: connection is not encrypted",
				slog.String("name", db.opts.name),
				slog.String("ssl_mode", db.cfg.SSLMode),
			)
		}
	}
	return nil
}

// Stop закрывает пул и ждёт возврата занятых соединений или ctx.Done().
// По дедлайну возвращает ошибку; закрытие продолжается в фоне. Повторный
// вызов безопасен.
func (db *DB) Stop(ctx context.Context) error {
	db.closePool()
	select {
	case <-db.closed:
		db.stopLog.Do(func() {
			db.opts.logger.LogAttrs(ctx, slog.LevelInfo, "pg: stopped", slog.String("name", db.opts.name))
		})
		return nil
	case <-ctx.Done():
		return fmt.Errorf("pg: close: connections still in use: %w", ctx.Err())
	}
}

// closePool запускает закрытие пула один раз: pgxpool.Close ждёт возврата
// всех соединений и не принимает контекст.
func (db *DB) closePool() {
	db.closeOnce.Do(func() {
		go func() {
			db.pool.Close()
			if db.metrics != nil {
				_ = db.metrics.Unregister()
			}
			close(db.closed)
		}()
	})
}

// Check — проверка здоровья: Ping на соединении пула, затем результат
// последней попытки открыть новое соединение. Если Ping прошёл, а
// последняя попытка упала (например, поставщик учётных данных недоступен),
// Check возвращает "pg: last connection attempt failed: …": так сбой виден
// при живых старых соединениях. Ошибка устаревает через 2×HealthCheckPeriod
// без новых неудачных попыток.
//
// Поэтому в readiness проверку регистрируют как health.Optional(): иначе
// сбой хранилища секретов выведет под из балансировки при рабочих
// соединениях. Ping занимает соединение пула: при исчерпанном пуле
// проверка ждёт свободное до таймаута health и падает.
func (db *DB) Check(ctx context.Context) error {
	if err := db.pinger.Ping(ctx); err != nil {
		return fmt.Errorf("pg: ping: %w", err)
	}
	if err := db.conn.lastErr(); err != nil {
		return fmt.Errorf("pg: last connection attempt failed: %w", err)
	}
	return nil
}
