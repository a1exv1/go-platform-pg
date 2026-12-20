package pg

import (
	"maps"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/a1exv1/go-platform-core/config"
)

func TestValidate(t *testing.T) {
	t.Parallel()
	ok := Config{Database: "app"}
	tests := []struct {
		name  string
		cfg   Config
		field string // пусто — ошибки нет
	}{
		{"zero with database", ok, ""},
		{"no database", Config{}, "Database"},
		{"bad ssl mode", with(ok, func(c *Config) { c.SSLMode = "bogus" }), "SSLMode"},
		{"verify-full", with(ok, func(c *Config) { c.SSLMode = "verify-full" }), ""},
		{"min above max", with(ok, func(c *Config) { c.MinConns, c.MaxConns = 5, 2 }), "MaxConns"},
		{"min idle above max", with(ok, func(c *Config) { c.MinIdleConns, c.MaxConns = 5, 2 }), "MinIdleConns"},
		{"negative max conns", with(ok, func(c *Config) { c.MaxConns = -1 }), "MaxConns"},
		{"negative min conns", with(ok, func(c *Config) { c.MinConns = -1 }), "MinConns"},
		{"negative min idle", with(ok, func(c *Config) { c.MinIdleConns = -1 }), "MinIdleConns"},
		{"negative connect timeout", with(ok, func(c *Config) { c.ConnectTimeout = -time.Second }), "ConnectTimeout"},
		{"negative statement timeout", with(ok, func(c *Config) { c.StatementTimeout = -time.Second }), "StatementTimeout"},
		{"negative lifetime", with(ok, func(c *Config) { c.MaxConnLifetime = -time.Second }), "MaxConnLifetime"},
		{"negative idle time", with(ok, func(c *Config) { c.MaxConnIdleTime = -time.Second }), "MaxConnIdleTime"},
		{"negative health period", with(ok, func(c *Config) { c.HealthCheckPeriod = -time.Second }), "HealthCheckPeriod"},
		{"negative slow threshold", with(ok, func(c *Config) { c.SlowQueryThreshold = -time.Second }), "SlowQueryThreshold"},
		{"jitter not below lifetime", with(ok, func(c *Config) { c.MaxConnLifetime, c.MaxConnLifetimeJitter = time.Minute, time.Minute }), "MaxConnLifetimeJitter"},
		{"jitter not below default lifetime", with(ok, func(c *Config) { c.MaxConnLifetimeJitter = time.Hour }), "MaxConnLifetimeJitter"},
		{"negative jitter means off", with(ok, func(c *Config) { c.MaxConnLifetimeJitter = -1 }), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.cfg.Validate()
			if tt.field == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.field) {
				t.Fatalf("Validate() = %v, want error naming %s", err, tt.field)
			}
		})
	}
}

func with(c Config, f func(*Config)) Config {
	f(&c)
	return c
}

func TestResolvedDefaults(t *testing.T) {
	t.Parallel()
	got := Config{Database: "app"}.resolved()
	want := Config{
		Host:                  "localhost",
		Port:                  5432,
		Database:              "app",
		SSLMode:               "prefer",
		ConnectTimeout:        5 * time.Second,
		MaxConns:              int32(max(4, runtime.GOMAXPROCS(0))),
		MaxConnLifetime:       30 * time.Minute,
		MaxConnLifetimeJitter: 3 * time.Minute,
		MaxConnIdleTime:       30 * time.Minute,
		HealthCheckPeriod:     time.Minute,
	}
	if got != want {
		t.Fatalf("resolved() = %+v\nwant %+v", got, want)
	}
}

func TestResolvedJitter(t *testing.T) {
	t.Parallel()
	if got := (Config{MaxConnLifetime: time.Hour}).resolved().MaxConnLifetimeJitter; got != 6*time.Minute {
		t.Fatalf("jitter = %v, want 6m", got)
	}
	if got := (Config{MaxConnLifetimeJitter: -1}).resolved().MaxConnLifetimeJitter; got != 0 {
		t.Fatalf("negative jitter resolved to %v, want 0", got)
	}
	if got := (Config{MaxConnLifetimeJitter: time.Second}).resolved().MaxConnLifetimeJitter; got != time.Second {
		t.Fatalf("explicit jitter resolved to %v, want 1s", got)
	}
}

// libpqEnv — переменные, которые pgconn v5.13.0 читает из окружения
// (pgconn/config.go, parseEnvSettings), кроме PGSERVICE и PGSERVICEFILE:
// их проверяет TestPoolConfigPGServiceError.
var libpqEnv = map[string]string{
	"PGHOST":               "env-host",
	"PGPORT":               "6543",
	"PGDATABASE":           "env-db",
	"PGUSER":               "env-user",
	"PGPASSWORD":           "env-password",
	"PGPASSFILE":           "/nonexistent/pgpass",
	"PGAPPNAME":            "env-app",
	"PGCONNECT_TIMEOUT":    "77",
	"PGSSLMODE":            "verify-full",
	"PGSSLKEY":             "/nonexistent/key",
	"PGSSLCERT":            "/nonexistent/cert",
	"PGSSLCERTMODE":        "require",
	"PGSSLSNI":             "0",
	"PGSSLROOTCERT":        "/nonexistent/root",
	"PGSSLPASSWORD":        "env-ssl-password",
	"PGSSLNEGOTIATION":     "direct",
	"PGTARGETSESSIONATTRS": "read-write",
	"PGTZ":                 "Asia/Tokyo",
	"PGOPTIONS":            "-c search_path=env",
	"PGMINPROTOCOLVERSION": "3.2",
	"PGMAXPROTOCOLVERSION": "latest",
	"PGCHANNELBINDING":     "require",
	"PGREQUIREAUTH":        "password",
}

func TestPoolConfigIgnoresLibpqEnv(t *testing.T) {
	cfg := Config{Host: "db.local", Port: 5433, Database: "app", User: "u", Password: config.NewSecret("p"), SSLMode: "disable"}.resolved()
	clean, err := poolConfig(cfg)
	if err != nil {
		t.Fatalf("poolConfig without env: %v", err)
	}
	for k, v := range libpqEnv {
		t.Setenv(k, v)
	}
	dirty, err := poolConfig(cfg)
	if err != nil {
		t.Fatalf("poolConfig with env: %v", err)
	}
	a, b := clean.ConnConfig, dirty.ConnConfig
	checks := []struct {
		name string
		eq   bool
	}{
		{"Host", a.Host == b.Host && b.Host == "db.local"},
		{"Port", a.Port == b.Port && b.Port == 5433},
		{"Database", a.Database == b.Database && b.Database == "app"},
		{"User", a.User == b.User && b.User == "u"},
		{"Password", b.Password == ""},
		{"RuntimeParams", maps.Equal(a.RuntimeParams, b.RuntimeParams)},
		{"TLSConfig", b.TLSConfig == nil},
		{"Fallbacks", len(b.Fallbacks) == 0},
		{"ValidateConnect", b.ValidateConnect == nil},
		{"ConnectTimeout", b.ConnectTimeout == 5*time.Second},
		{"SSLNegotiation", a.SSLNegotiation == b.SSLNegotiation},
		{"MinProtocolVersion", a.MinProtocolVersion == b.MinProtocolVersion},
		{"MaxProtocolVersion", a.MaxProtocolVersion == b.MaxProtocolVersion},
		{"ChannelBinding", a.ChannelBinding == b.ChannelBinding},
		{"RequireAuth", a.RequireAuth == b.RequireAuth},
		{"SSLCertMode", a.SSLCertMode == b.SSLCertMode},
	}
	for _, c := range checks {
		if !c.eq {
			t.Errorf("%s depends on libpq environment", c.name)
		}
	}
}

func TestPoolConfigPGServiceError(t *testing.T) {
	cfg := Config{Database: "app", User: "u"}.resolved()
	t.Run("PGSERVICE", func(t *testing.T) {
		t.Setenv("PGSERVICE", "nosuch")
		_, err := poolConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), "PGSERVICE") {
			t.Fatalf("poolConfig = %v, want error naming PGSERVICE", err)
		}
	})
	t.Run("PGSERVICEFILE", func(t *testing.T) {
		t.Setenv("PGSERVICE", "nosuch")
		t.Setenv("PGSERVICEFILE", t.TempDir()+"/missing.conf")
		_, err := poolConfig(cfg)
		if err == nil || !strings.Contains(err.Error(), "PGSERVICEFILE") {
			t.Fatalf("poolConfig = %v, want error naming PGSERVICEFILE", err)
		}
	})
}

func TestPoolConfigRuntimeParams(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  Config
		want map[string]string
	}{
		{"none", Config{Database: "app", User: "u"}, map[string]string{}},
		{"all", Config{
			Database: "app", User: "u",
			ApplicationName:  "orders",
			SearchPath:       "orders, public",
			StatementTimeout: 3 * time.Second,
		}, map[string]string{
			"application_name":  "orders",
			"search_path":       "orders, public",
			"statement_timeout": "3000",
		}},
		// statement_timeout задаётся в миллисекундах: дробная часть
		// округляется вверх, иначе 500µs стали бы 0 — без ограничения.
		{
			"sub-millisecond timeout",
			Config{Database: "app", User: "u", StatementTimeout: 500 * time.Microsecond},
			map[string]string{"statement_timeout": "1"},
		},
		{
			"fractional timeout",
			Config{Database: "app", User: "u", StatementTimeout: 1500 * time.Microsecond},
			map[string]string{"statement_timeout": "2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pc, err := poolConfig(tt.cfg.resolved())
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(pc.ConnConfig.RuntimeParams, tt.want) {
				t.Fatalf("RuntimeParams = %v, want %v", pc.ConnConfig.RuntimeParams, tt.want)
			}
		})
	}
}

func TestPoolConfigPoolFields(t *testing.T) {
	t.Parallel()
	cfg := Config{
		Database: "app", User: "u",
		MaxConns: 7, MinConns: 2, MinIdleConns: 1,
		MaxConnLifetime: time.Hour, MaxConnLifetimeJitter: time.Minute,
		MaxConnIdleTime: 2 * time.Minute, HealthCheckPeriod: 3 * time.Second,
		ConnectTimeout: 4 * time.Second,
	}.resolved()
	pc, err := poolConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if pc.MaxConns != 7 || pc.MinConns != 2 || pc.MinIdleConns != 1 ||
		pc.MaxConnLifetime != time.Hour || pc.MaxConnLifetimeJitter != time.Minute ||
		pc.MaxConnIdleTime != 2*time.Minute || pc.HealthCheckPeriod != 3*time.Second ||
		pc.ConnConfig.ConnectTimeout != 4*time.Second {
		t.Fatalf("pool fields not applied: %+v", pc)
	}
}

func TestPoolConfigPasswordNotInConnString(t *testing.T) {
	t.Parallel()
	pc, err := poolConfig(Config{Database: "app", User: "u", Password: config.NewSecret("s3cr3t")}.resolved())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(pc.ConnString(), "s3cr3t") || pc.ConnConfig.Password != "" {
		t.Fatal("password must be set per connection, not in the connection string")
	}
}
