package pgtest

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/a1exv1/go-platform-core/config"

	pg "github.com/a1exv1/go-platform-pg"
	"github.com/a1exv1/go-platform-pg/internal/connstr"
)

const (
	templateDB     = "pgtest_template"
	adminDB        = "postgres"
	adminUser      = "postgres"
	adminPassword  = "postgres"
	cleanupTimeout = 30 * time.Second
	connectTimeout = "10" // секунды
)

// Server — запущенный контейнер Postgres с мигрированной шаблонной базой.
type Server struct {
	ctr  *postgres.PostgresContainer
	host string
	port uint16
	seq  atomic.Int64
}

// Start запускает контейнер и применяет миграцию к шаблонной базе. При
// ошибке контейнер останавливается.
func Start(ctx context.Context, opts ...Option) (*Server, error) {
	o := options{image: defaultImage}
	for _, opt := range opts {
		opt(&o)
	}
	ctr, err := postgres.Run(ctx, o.image,
		postgres.WithDatabase(templateDB),
		postgres.WithUsername(adminUser),
		postgres.WithPassword(adminPassword),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		if ctr != nil {
			_ = testcontainers.TerminateContainer(ctr)
		}
		return nil, fmt.Errorf("pgtest: start container: %w", err)
	}
	s := &Server{ctr: ctr}
	if err := s.init(ctx, o.migrate); err != nil {
		_ = testcontainers.TerminateContainer(ctr)
		return nil, err
	}
	return s, nil
}

func (s *Server) init(ctx context.Context, migrate func(context.Context, *pgx.Conn) error) error {
	host, err := s.ctr.Host(ctx)
	if err != nil {
		return fmt.Errorf("pgtest: container host: %w", err)
	}
	port, err := s.ctr.MappedPort(ctx, "5432/tcp")
	if err != nil {
		return fmt.Errorf("pgtest: container port: %w", err)
	}
	s.host, s.port = host, port.Num()

	if migrate != nil {
		conn, err := s.connect(ctx, templateDB)
		if err != nil {
			return err
		}
		err = migrate(ctx, conn)
		_ = conn.Close(ctx)
		if err != nil {
			return fmt.Errorf("pgtest: migrate: %w", err)
		}
	}
	return s.admin(ctx, "ALTER DATABASE "+pgx.Identifier{templateDB}.Sanitize()+" WITH is_template = true")
}

// connect открывает соединение суперпользователя с базой. Переменные PG*
// на него не влияют, кроме PGSERVICE и PGSERVICEFILE: их pgx читает сам.
func (s *Server) connect(ctx context.Context, database string) (*pgx.Conn, error) {
	kvs := []connstr.KV{
		{Key: "host", Value: s.host},
		{Key: "port", Value: strconv.Itoa(int(s.port))},
		{Key: "dbname", Value: database},
		{Key: "user", Value: adminUser},
		{Key: "password", Value: adminPassword},
		{Key: "sslmode", Value: "disable"},
		{Key: "sslrootcert", Value: ""},
		{Key: "connect_timeout", Value: connectTimeout},
	}
	cc, err := pgx.ParseConfig(connstr.Build(append(kvs, connstr.EnvDefaults()...)))
	if err != nil {
		return nil, fmt.Errorf("pgtest: connect to %s: %w", database, err)
	}
	cc.RuntimeParams = map[string]string{}
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return nil, fmt.Errorf("pgtest: connect to %s: %w", database, err)
	}
	return conn, nil
}

// admin выполняет команду в базе postgres.
func (s *Server) admin(ctx context.Context, sql string) error {
	conn, err := s.connect(ctx, adminDB)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("pgtest: %s: %w", sql, err)
	}
	return nil
}

// Close останавливает и удаляет контейнер.
func (s *Server) Close(ctx context.Context) error {
	if err := testcontainers.TerminateContainer(s.ctr, testcontainers.StopContext(ctx)); err != nil {
		return fmt.Errorf("pgtest: stop container: %w", err)
	}
	return nil
}

// Config создаёт базу из шаблона и возвращает конфиг подключения к ней.
// База удаляется в tb.Cleanup (DROP DATABASE … WITH (FORCE)).
func (s *Server) Config(tb testing.TB) pg.Config {
	tb.Helper()
	name := "pgtest_" + strconv.FormatInt(s.seq.Add(1), 10) + "_" + strconv.Itoa(os.Getpid())
	ident := pgx.Identifier{name}.Sanitize()
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	if err := s.admin(ctx, "CREATE DATABASE "+ident+" TEMPLATE "+pgx.Identifier{templateDB}.Sanitize()); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if err := s.admin(ctx, "DROP DATABASE "+ident+" WITH (FORCE)"); err != nil {
			tb.Error(err)
		}
	})
	cfg := s.AdminConfig()
	cfg.Database = name
	return cfg
}

// DB создаёт базу через [Server.Config], затем pg.New и Start; Stop — в
// tb.Cleanup.
func (s *Server) DB(tb testing.TB, opts ...pg.Option) *pg.DB {
	tb.Helper()
	db, err := pg.New(s.Config(tb), opts...)
	if err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	if err := db.Start(ctx); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if err := db.Stop(ctx); err != nil {
			tb.Error(err)
		}
	})
	return db
}

// AdminConfig — конфиг суперпользователя к базе postgres: роли, пароли,
// проверки pg_database.
func (s *Server) AdminConfig() pg.Config {
	return pg.Config{
		Host:     s.host,
		Port:     s.port,
		Database: adminDB,
		User:     adminUser,
		Password: config.NewSecret(adminPassword),
		SSLMode:  "disable",
	}
}
