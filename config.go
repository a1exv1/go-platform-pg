package pg

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/a1exv1/go-platform-core/config"

	"github.com/a1exv1/go-platform-pg/internal/connstr"
)

// Умолчания, которые подставляет New для нулевых полей Config.
const (
	defaultHost              = "localhost"
	defaultPort              = 5432
	defaultSSLMode           = "prefer"
	defaultConnectTimeout    = 5 * time.Second
	defaultMaxConnLifetime   = 30 * time.Minute
	defaultMaxConnIdleTime   = 30 * time.Minute
	defaultHealthCheckPeriod = time.Minute
	minDefaultMaxConns       = 4
)

// Config — настройки подключения и пула. Имена переменных окружения
// «голые»: префикс (в шаблоне — PG_) задаёт сервис через envPrefix.
//
// Нулевое значение поля означает значение по умолчанию: его подставляет
// [New], поэтому Config, заполненный любым загрузчиком, получает те же
// умолчания. Действующие значения читайте у пула: db.Pool().Config().
//
// Переменные libpq (PGHOST, PGPASSWORD, PGSSLMODE и др.) не читаются:
// конфиг pgx строится явно из полей Config. Исключение — PGSERVICE и
// PGSERVICEFILE: pgx читает их сам, и отменить это нельзя (см. [New]).
type Config struct {
	// Host — адрес сервера. По умолчанию localhost.
	Host string `env:"HOST"`
	// Port — порт сервера. По умолчанию 5432.
	Port uint16 `env:"PORT"`
	// Database — имя базы. Обязательно.
	Database string `env:"DATABASE"`
	// User — имя пользователя. Обязательно, если учётные данные не
	// приходят через [WithCredentials].
	User string `env:"USER"`
	// Password — пароль. Без [WithCredentials] используется для всех
	// соединений.
	Password config.Secret `env:"PASSWORD"`
	// SSLMode — режим TLS libpq: disable, allow, prefer, require,
	// verify-ca, verify-full. По умолчанию prefer: локальный Postgres без
	// TLS работает без настройки; в продакшене — verify-full.
	SSLMode string `env:"SSL_MODE"`
	// SSLRootCert — путь к сертификату CA для verify-ca и verify-full.
	// Пусто — системные корневые сертификаты.
	SSLRootCert string `env:"SSL_ROOT_CERT"`
	// ApplicationName — application_name соединений. Пусто — не задаётся.
	ApplicationName string `env:"APPLICATION_NAME"`
	// SearchPath — search_path соединений. Пусто — умолчание сервера.
	SearchPath string `env:"SEARCH_PATH"`
	// ConnectTimeout — таймаут установки соединения. По умолчанию 5s.
	ConnectTimeout time.Duration `env:"CONNECT_TIMEOUT"`
	// StatementTimeout — statement_timeout соединений. 0 — не задаётся.
	StatementTimeout time.Duration `env:"STATEMENT_TIMEOUT"`
	// MaxConns — размер пула. По умолчанию max(4, GOMAXPROCS): с Go 1.25
	// GOMAXPROCS учитывает квоту CPU контейнера.
	MaxConns int32 `env:"MAX_CONNS"`
	// MinConns — минимум соединений в пуле. По умолчанию 0.
	MinConns int32 `env:"MIN_CONNS"`
	// MinIdleConns — минимум простаивающих соединений. По умолчанию 0.
	MinIdleConns int32 `env:"MIN_IDLE_CONNS"`
	// MaxConnLifetime — время жизни соединения. По умолчанию 30m: за это
	// время новые учётные данные поставщика вступают в силу.
	MaxConnLifetime time.Duration `env:"MAX_CONN_LIFETIME"`
	// MaxConnLifetimeJitter — разброс времени жизни, чтобы соединения не
	// закрывались разом. По умолчанию MaxConnLifetime/10; отрицательное
	// значение — без разброса. pgx округляет разброс до целых секунд.
	MaxConnLifetimeJitter time.Duration `env:"MAX_CONN_LIFETIME_JITTER"`
	// MaxConnIdleTime — время простоя, после которого соединение
	// закрывается. По умолчанию 30m.
	MaxConnIdleTime time.Duration `env:"MAX_CONN_IDLE_TIME"`
	// HealthCheckPeriod — период фоновой проверки соединений пула. По
	// умолчанию 1m.
	HealthCheckPeriod time.Duration `env:"HEALTH_CHECK_PERIOD"`
	// SlowQueryThreshold — порог медленного запроса для записи в лог.
	// 0 — выключено.
	SlowQueryThreshold time.Duration `env:"SLOW_QUERY_THRESHOLD"`
}

var sslModes = map[string]bool{
	"disable": true, "allow": true, "prefer": true,
	"require": true, "verify-ca": true, "verify-full": true,
}

// Validate проверяет поля. Нулевые значения допустимы: это умолчания.
// Ошибка называет поле Go, а не переменную окружения.
func (c Config) Validate() error {
	var errs []error
	if c.Database == "" {
		errs = append(errs, errors.New("pg: Database is required"))
	}
	if c.SSLMode != "" && !sslModes[c.SSLMode] {
		errs = append(errs, fmt.Errorf("pg: SSLMode %q is not one of disable, allow, prefer, require, verify-ca, verify-full", c.SSLMode))
	}
	for _, d := range []struct {
		name string
		v    time.Duration
	}{
		{"ConnectTimeout", c.ConnectTimeout},
		{"StatementTimeout", c.StatementTimeout},
		{"MaxConnLifetime", c.MaxConnLifetime},
		{"MaxConnIdleTime", c.MaxConnIdleTime},
		{"HealthCheckPeriod", c.HealthCheckPeriod},
		{"SlowQueryThreshold", c.SlowQueryThreshold},
	} {
		if d.v < 0 {
			errs = append(errs, fmt.Errorf("pg: %s must not be negative", d.name))
		}
	}
	for _, n := range []struct {
		name string
		v    int32
	}{
		{"MaxConns", c.MaxConns},
		{"MinConns", c.MinConns},
		{"MinIdleConns", c.MinIdleConns},
	} {
		if n.v < 0 {
			errs = append(errs, fmt.Errorf("pg: %s must not be negative", n.name))
		}
	}
	r := c.resolved()
	if r.MinConns > r.MaxConns {
		errs = append(errs, fmt.Errorf("pg: MaxConns (%d) must not be less than MinConns (%d)", r.MaxConns, r.MinConns))
	}
	if r.MinIdleConns > r.MaxConns {
		errs = append(errs, fmt.Errorf("pg: MaxConns (%d) must not be less than MinIdleConns (%d)", r.MaxConns, r.MinIdleConns))
	}
	if c.MaxConnLifetimeJitter > 0 && c.MaxConnLifetimeJitter >= r.MaxConnLifetime {
		errs = append(errs, fmt.Errorf("pg: MaxConnLifetimeJitter (%v) must be less than MaxConnLifetime (%v)", c.MaxConnLifetimeJitter, r.MaxConnLifetime))
	}
	return errors.Join(errs...)
}

// resolved возвращает копию с подставленными умолчаниями.
func (c Config) resolved() Config {
	if c.Host == "" {
		c.Host = defaultHost
	}
	if c.Port == 0 {
		c.Port = defaultPort
	}
	if c.SSLMode == "" {
		c.SSLMode = defaultSSLMode
	}
	if c.ConnectTimeout == 0 {
		c.ConnectTimeout = defaultConnectTimeout
	}
	if c.MaxConns == 0 {
		c.MaxConns = int32(max(minDefaultMaxConns, runtime.GOMAXPROCS(0))) //nolint:gosec // число процессоров помещается в int32
	}
	if c.MaxConnLifetime == 0 {
		c.MaxConnLifetime = defaultMaxConnLifetime
	}
	switch {
	case c.MaxConnLifetimeJitter == 0:
		c.MaxConnLifetimeJitter = c.MaxConnLifetime / 10
	case c.MaxConnLifetimeJitter < 0:
		c.MaxConnLifetimeJitter = 0
	}
	if c.MaxConnIdleTime == 0 {
		c.MaxConnIdleTime = defaultMaxConnIdleTime
	}
	if c.HealthCheckPeriod == 0 {
		c.HealthCheckPeriod = defaultHealthCheckPeriod
	}
	return c
}

// poolConfig строит конфиг pgxpool из уже разрешённого Config.
//
// pgx сливает умолчания, переменные libpq и строку подключения, и
// отключить чтение окружения нельзя (ADR 0001, п. 5). Поэтому каждый
// ключ, который pgx взял бы из окружения или файлов по умолчанию, задан
// явно, а RuntimeParams после разбора заменяются целиком. Пароль в строку
// не попадает: его ставит BeforeConnect.
func poolConfig(c Config) (*pgxpool.Config, error) {
	kvs := []connstr.KV{
		{Key: "host", Value: c.Host},
		{Key: "port", Value: strconv.Itoa(int(c.Port))},
		{Key: "dbname", Value: c.Database},
		{Key: "user", Value: c.User},
		{Key: "sslmode", Value: c.SSLMode},
		{Key: "sslrootcert", Value: c.SSLRootCert},
		{Key: "sslcert", Value: ""},
		{Key: "sslkey", Value: ""},
		{Key: "sslpassword", Value: ""},
		{Key: "sslcertmode", Value: "allow"},
		{Key: "sslsni", Value: "1"},
		{Key: "sslnegotiation", Value: "postgres"},
		{Key: "passfile", Value: ""},
		{Key: "connect_timeout", Value: connectTimeoutSeconds(c.ConnectTimeout)},
		{Key: "target_session_attrs", Value: "any"},
		{Key: "channel_binding", Value: "prefer"},
		{Key: "require_auth", Value: ""},
		{Key: "min_protocol_version", Value: "3.0"},
		{Key: "max_protocol_version", Value: "3.0"},
	}
	pc, err := pgxpool.ParseConfig(connstr.Build(kvs))
	if err != nil {
		return nil, serviceEnvError(err)
	}
	cc := pc.ConnConfig
	cc.ConnectTimeout = c.ConnectTimeout
	cc.User = c.User // пустое имя pgx заменил бы именем пользователя ОС
	cc.Password = ""
	cc.RuntimeParams = runtimeParams(c)

	pc.MaxConns = c.MaxConns
	pc.MinConns = c.MinConns
	pc.MinIdleConns = c.MinIdleConns
	pc.MaxConnLifetime = c.MaxConnLifetime
	pc.MaxConnLifetimeJitter = c.MaxConnLifetimeJitter
	pc.MaxConnIdleTime = c.MaxConnIdleTime
	pc.HealthCheckPeriod = c.HealthCheckPeriod
	return pc, nil
}

// connectTimeoutSeconds округляет таймаут вверх до секунд: connect_timeout
// задаётся в секундах, а 0 означал бы «без таймаута». Точное значение
// затем ставится в ConnConfig.ConnectTimeout.
func connectTimeoutSeconds(d time.Duration) string {
	return strconv.FormatInt(int64((d+time.Second-1)/time.Second), 10)
}

func runtimeParams(c Config) map[string]string {
	p := map[string]string{}
	if c.ApplicationName != "" {
		p["application_name"] = c.ApplicationName
	}
	if c.SearchPath != "" {
		p["search_path"] = c.SearchPath
	}
	if c.StatementTimeout > 0 {
		p["statement_timeout"] = strconv.FormatInt(c.StatementTimeout.Milliseconds(), 10)
	}
	return p
}

// serviceEnvError объясняет ошибку разбора, вызванную PGSERVICE или
// PGSERVICEFILE: pgx читает их сами, и явная строка их не отменяет.
// Окружение читается только для текста ошибки.
func serviceEnvError(err error) error {
	for _, name := range []string{"PGSERVICEFILE", "PGSERVICE"} {
		if _, ok := os.LookupEnv(name); ok {
			return fmt.Errorf("pg: environment variable %s is set: pgx reads it and it cannot be overridden; unset it: %w", name, err)
		}
	}
	return fmt.Errorf("pg: parse connection settings: %w", err)
}
