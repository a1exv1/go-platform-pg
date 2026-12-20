# go-platform-pg

Модуль платформы `go-platform` для PostgreSQL на [pgx v5](https://github.com/jackc/pgx):

- пул как `lifecycle.Component` и `health.Checker`;
- конфиг по контракту платформы, переменные libpq не влияют на подключение;
- сменяемые учётные данные через поставщика;
- транзакции через контекст: use case не знает о драйвере;
- трейсы и метрики OpenTelemetry по semantic conventions БД;
- тестовые хелперы на testcontainers (`pgtest`).

Запросы идут через родной пул pgx или через исполнитель из контекста: обёрток над запросами нет, код [sqlc](https://sqlc.dev) работает как есть.

## Установка

```sh
go get github.com/a1exv1/go-platform-pg@latest
```

Требуется Go 1.26 или новее.

## Пример

```go
type Config struct {
	PG pg.Config `envPrefix:"PG_"`
}

func main() {
	cfg, err := config.Load[Config]()
	if err != nil { /* … */ }

	db, err := pg.New(cfg.PG)
	if err != nil { /* … */ }

	app := lifecycle.New(lifecycle.ServicePreset())
	app.Add("postgres", db)
	hl := health.New()
	hl.AddReadiness(db, health.Optional())

	orders := orderRepo{db: db}       // адаптер: db.Executor(ctx)
	placeOrder := PlaceOrder{Tx: db, Orders: orders} // use case: порт Transactor
	// …
}
```

Проверку здоровья регистрируйте как `health.Optional()`. `Check` сообщает и о неудачной последней попытке открыть соединение (например, хранилище секретов недоступно). Без новых неудач такая ошибка устаревает через `2 × HealthCheckPeriod`. Без `Optional` такой сбой вывел бы под из балансировки при живых соединениях.

Полный цикл (запуск, транзакция через порт, хук после фиксации, смена пароля, остановка) — `Example_serviceLifecycle` в [example_service_integration_test.go](example_service_integration_test.go).

## Переменные окружения

Имена «голые», префикс задаёт сервис через `envPrefix` (в шаблоне — `PG_`). Нулевое значение означает умолчание, его подставляет `New`. Действующие значения читаются у пула: `db.Pool().Config()`.

| Поле | Переменная | Умолчание | Ограничения |
|---|---|---|---|
| `Host` | `HOST` | `localhost` | — |
| `Port` | `PORT` | `5432` | — |
| `Database` | `DATABASE` | — | обязательно |
| `User` | `USER` | — | обязательно без `WithCredentials` |
| `Password` | `PASSWORD` | пусто | `config.Secret` |
| `SSLMode` | `SSL_MODE` | `prefer` | `disable`, `allow`, `prefer`, `require`, `verify-ca`, `verify-full` |
| `SSLRootCert` | `SSL_ROOT_CERT` | системные корни | путь к файлу CA |
| `ApplicationName` | `APPLICATION_NAME` | не задаётся | — |
| `SearchPath` | `SEARCH_PATH` | умолчание сервера | — |
| `ConnectTimeout` | `CONNECT_TIMEOUT` | `5s` | ≥ 0 |
| `StatementTimeout` | `STATEMENT_TIMEOUT` | не задаётся | ≥ 0; округляется вверх до миллисекунд |
| `MaxConns` | `MAX_CONNS` | `max(4, GOMAXPROCS)` | ≥ `MinConns` |
| `MinConns` | `MIN_CONNS` | 0 | ≥ 0 |
| `MinIdleConns` | `MIN_IDLE_CONNS` | 0 | ≥ 0; ≤ `MaxConns` |
| `MaxConnLifetime` | `MAX_CONN_LIFETIME` | `30m` | ≥ 0 |
| `MaxConnLifetimeJitter` | `MAX_CONN_LIFETIME_JITTER` | `MaxConnLifetime / 10`; отрицательное — без разброса | меньше `MaxConnLifetime` |
| `MaxConnIdleTime` | `MAX_CONN_IDLE_TIME` | `30m` | ≥ 0 |
| `HealthCheckPeriod` | `HEALTH_CHECK_PERIOD` | `1m` | ≥ 0 |
| `SlowQueryThreshold` | `SLOW_QUERY_THRESHOLD` | выключено | ≥ 0 |

- `SSLMode=prefer` нужен, чтобы локальный Postgres без TLS работал без настройки. В продакшене задавайте `verify-full`. Если `SSLMode` не `disable`, а соединение открылось без TLS, `Start` пишет предупреждение `pg: connection is not encrypted`.
- `MaxConns` по умолчанию учитывает квоту CPU контейнера: с Go 1.25 `GOMAXPROCS` берёт её из cgroup. Умолчание pgx (`NumCPU`) — ядра узла.
- `MaxConnLifetime` 30m (у pgx 1h) задаёт, за какое время новый пароль поставщика доходит до всех соединений.
- Переменные libpq (`PGHOST`, `PGPASSWORD`, `PGSSLMODE` и др.) и файлы `~/.pgpass`, `~/.postgresql/*` не читаются: каждый ключ строки подключения задан явно.

### Опции `New`

| Опция | Умолчание |
|---|---|
| `WithLogger(l)` | `slog.Default()` на момент `New` |
| `WithTracerProvider(tp)`, `WithMeterProvider(mp)` | глобальные провайдеры OTel |
| `WithName(name)` | `postgres`: имя проверки здоровья и пула в метриках |
| `WithCredentials(fn)` | пароль из `Config.Password` |
| `WithTypes(names...)` | — : свои типы (enum, composite, domain) регистрируются на каждом соединении вместе с массивами |
| `WithQueryText()` | выключено: `db.query.text` в спанах |
| `WithTxFinishTimeout(d)` | `10s`: таймаут `COMMIT` и `ROLLBACK` |
| `WithPoolConfig(fn)` | — : точка расширения над готовым `*pgxpool.Config` (TLS, `Fallbacks`, `PrepareConn`) |

`WithPoolConfig` не затирает хуки модуля: свои `BeforeConnect` и `AfterConnect` вызываются после модульных, `Tracer` объединяется через `multitracer`.

## Транзакции

Use case объявляет порт и не импортирует ни `pg`, ни pgx:

```go
type Transactor interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}
```

Порту удовлетворяют `*pg.DB` и `*pg.Transactor`. Репозиторий берёт исполнитель из контекста: внутри `Do` это транзакция, вне — пул.

```go
func (r orderRepo) Insert(ctx context.Context, o Order) error {
	return orders.New(r.db.Executor(ctx)).InsertOrder(ctx, o.ID) // код sqlc
}
```

- `Do` открывает транзакцию или присоединяется к открытой. Ошибка fn откатывает транзакцию, паника откатывает и пробрасывается. `COMMIT` и `ROLLBACK` идут на контексте без отмены с таймаутом `WithTxFinishTimeout`: откат на отменённом контексте уничтожил бы соединение.
- Вложенный `Do` не фиксирует: ошибка возвращается вызывающему. Если тот её проглотит, записи вложенного вызова будут зафиксированы.
- Опции задаются при сборке, а не при вызове: `db.Transactor(pg.TxIsolation(pgx.Serializable), pg.TxRetry(5))`. Use case получает свой режим через тот же порт.
  - `TxIsolation`, `TxReadOnly` — режим транзакции. Вложенный вызов с уровнем выше внешнего (или при незаданном внешнем) возвращает `ErrTxOptionsConflict`.
  - `TxSavepoint()` во вложенном вызове открывает `SAVEPOINT`: ошибка откатывает только его.
  - `TxRetry(n)` повторяет транзакцию целиком при SQLSTATE `40001` и `40P01` с экспоненциальной паузой. fn обязан быть повторяемым. Во вложенном вызове опция не действует.
- `db.AfterCommit(ctx, fn)` выполняет fn после успешного `COMMIT`; вне транзакции — сразу. Хуки из откатанного savepoint и из неудачной попытки повтора отбрасываются. Паника хука пишется в лог. Хуки не долговечны: падение процесса между `COMMIT` и хуком их теряет. Долговечная работа — outbox.
- `db.Detach(ctx)` — контекст без транзакции: для записи, которая должна пережить откат (аудит), и для горутин внутри `Do` (`pgx.Tx` не потокобезопасна).
- `db.Tx(ctx)` отдаёт транзакцию для библиотек, которым нужна `pgx.Tx`. Её `Commit` и `Rollback` возвращают `ErrTxOwned`: фиксацией владеет `Do`.
- Контекст, переживший `Do` (горутина), даёт `ErrTxDone`.

`DB.Tx`, `DB.Executor` и `DB.Pool` вызывают только адаптеры. В шаблоне правило depguard запрещает пакетам use case и домена импортировать `pg` и pgx.

## Наблюдаемость

Спаны (kind client) на запрос, batch и `COPY`. Имя спана — имя запроса из комментария sqlc (`-- name: GetOrder :one` → `GetOrder`); у служебных команд транзакций `Do` — `BEGIN`, `COMMIT` и т. д.; иначе — `db.namespace`. Текст SQL как имя не используется.

`db.query.text` по умолчанию не пишется, включается `WithQueryText()`. Это отступление от рекомендации semconv: рукописный SQL может содержать литералы, а бэкенд трейсов защищён хуже базы. Параметры запроса не пишутся никогда. Описание статуса спана с ошибкой — только `SQLSTATE <код>` или тип ошибки: текст ошибок Postgres и pgx может содержать значения (`invalid input syntax for type integer: "…"`). Полный текст ошибки пишется только при `WithQueryText()`.

Метрики: `db.client.operation.duration` (stable), метрики пула `db.client.connection.*` и `platform.pg.tx.retries`. Метрики пула в semconv имеют статус Development: их имена могут измениться вместе с semconv.

При `SlowQueryThreshold > 0` запрос дольше порога пишется в лог `pg: slow query` с именем запроса, длительностью и порогом, без текста и параметров.

## Рецепты

### Сменяемые учётные данные

```go
db, err := pg.New(cfg.PG, pg.WithCredentials(store.DatabaseCredentials("orders-rw")))
```

Поставщик вызывается при каждом новом соединении пула. Он кеширует пару «имя, пароль» до истечения аренды, а `MaxConnLifetime` должен быть меньше срока аренды. Пример поставщика, который читает файлы агента хранилища через `config.ReadDir`, — `ExampleWithCredentials`. Ошибку поставщика видно в `Acquire`, в `Check` и в логе; секрет в текст ошибки класть нельзя.

### Задача в очередь в той же транзакции

Адаптер очереди берёт транзакцию из контекста; use case вызывает его внутри `Do`:

```go
func (q *Queue) EnqueueReport(ctx context.Context, id int64) error {
	tx, ok := q.db.Tx(ctx)
	if !ok {
		return errors.New("queue: EnqueueReport must run inside a transaction")
	}
	_, err := q.river.InsertTx(ctx, tx, ReportArgs{OrderID: id}, nil)
	return err
}
```

Рецепт с настоящим [River](https://riverqueue.com) проверяется в модуле [examples/](examples/queue): клиент очереди не попадает в `go.mod` модуля `pg`.

### `Update(ctx, id, fn)`

Репозиторий открывает `db.Do`, читает агрегат `SELECT … FOR UPDATE` через `db.Executor(ctx)`, вызывает функцию домена и сохраняет. Use case не видит транзакцию; изнутри внешнего `Do` метод присоединяется к нему. Пример — `Example_update`.

### Миграции

Миграции — забота сервиса и CI; модуль от инструмента не зависит. `pgtest.WithMigrate` получает `*pgx.Conn`:

```go
// goose: database/sql поверх того же конфига.
pgtest.WithMigrate(func(ctx context.Context, conn *pgx.Conn) error {
	db := stdlib.OpenDB(*conn.Config())
	defer db.Close()
	p, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
})

// tern: работает с *pgx.Conn напрямую.
pgtest.WithMigrate(func(ctx context.Context, conn *pgx.Conn) error {
	m, err := migrate.NewMigrator(ctx, conn, "schema_version")
	if err != nil {
		return err
	}
	if err := m.LoadMigrations(os.DirFS("migrations")); err != nil {
		return err
	}
	return m.Migrate(ctx)
})
```

### `DATABASE_URL`

Модуль не разбирает URL: поля `Config` явные. Если окружение даёт только URL:

```go
u, err := url.Parse(os.Getenv("DATABASE_URL"))
if err != nil { /* … */ }
password, _ := u.User.Password()
port, _ := strconv.ParseUint(u.Port(), 10, 16)
cfg := pg.Config{Host: u.Hostname(), Port: uint16(port), Database: strings.TrimPrefix(u.Path, "/"),
	User: u.User.Username(), Password: config.NewSecret(password), SSLMode: u.Query().Get("sslmode")}
```

### `database/sql` без модуля

```go
sqlDB, err := sql.Open("pgx", dsn) // github.com/jackc/pgx/v5/stdlib
app.Add("postgres", lifecycle.Closer(sqlDB))
hl.AddReadiness(health.CheckFunc("postgres", sqlDB.PingContext), health.Optional())
```

### Тесты с `pgtest`

Один контейнер на тестовый пакет, каждый тест — своя база из мигрированного шаблона:

```go
var srv *pgtest.Server

func TestMain(m *testing.M) {
	ctx := context.Background()
	var err error
	srv, err = pgtest.Start(ctx, pgtest.WithMigrate(migrate))
	if err != nil { /* … */ }
	code := m.Run()
	_ = srv.Close(ctx)
	os.Exit(code)
}

func TestOrders(t *testing.T) {
	t.Parallel()
	db := srv.DB(t) // своя база; Stop и DROP DATABASE — в t.Cleanup
	// …
}
```

Образ по умолчанию — `postgres:18-alpine` (`pgtest.WithImage`). Служебные соединения `pgtest` (миграция шаблона, создание и удаление баз) не читают переменные `PG*`, кроме `PGSERVICE` и `PGSERVICEFILE`.

## Ограничения

- `PGSERVICE` и `PGSERVICEFILE` pgx читает сам, и отменить это нельзя. Если такой сервис не найден, `New` возвращает ошибку с именем переменной. Не задавайте их в окружении сервиса.
- `Stop` ждёт возврата занятых соединений: `pgxpool.Close` не принимает контекст. По дедлайну `Stop` возвращает `pg: close: connections still in use` и закрывает пул в фоне.
- Если `Start` упал, он закрывает пул и ждёт этого не дольше своего `ctx`: соединение, взятое из `Pool()` до `Start`, не задержит запуск. Закрытие продолжается в фоне.
- Отмена контекста во время запроса закрывает соединение (поведение pgx по умолчанию). Транзакцию откатывает сервер, пул открывает новое соединение. Отправить `CancelRequest` вместо закрытия можно через `WithPoolConfig` (`ConnConfig.BuildContextWatcherHandler`).
- `Check` занимает соединение пула: при исчерпанном пуле проверка ждёт свободное до таймаута `health` и падает.

## Направление импортов

`pg` → `core` (`lifecycle`, `health`, `config`), pgx, OTel API. Без `otelx`, gRPC, Prometheus-клиента, OTel SDK, клиентов хранилищ секретов и testcontainers. `pgtest` → `pg`, testcontainers. Проверяют [.golangci.local.yml](.golangci.local.yml) и [internal/archtest](internal/archtest): граф пакетов и граф модулей ([modules.txt](internal/archtest/modules.txt)). Модули testcontainers приходят в `go list -m all`, но не дают пакетов в граф `pg`.

## Разработка

Нужен [Task](https://taskfile.dev) v3.55.0 или новее (без установки: `go run github.com/go-task/task/v3/cmd/task@v3.55.0 <задача>`).

```sh
task lint test        # после каждого изменения
task test-integration # нужен Docker
task cover vuln       # перед релизом
task --list           # все задачи
```

Модуль [examples/](examples) проверяется так же: `cd examples && task lint test test-integration`.

Общие задачи, версии инструментов и эталон конфига golangci-lint живут в [go-platform-ci](https://github.com/a1exv1/go-platform-ci): `Taskfile.yml` подключает его `taskfiles/go.yml` по тегу, CI вызывает его reusable workflow той же версии. `.golangci.yml` собирается задачей `lint-config` из эталона и [.golangci.local.yml](.golangci.local.yml) и не коммитится.

Одновременная правка с `go-platform-core` — через `go.work` (не коммитится).

Renovate (пресет `library` из go-platform-ci) обновляет версию go-platform-ci, а в `go.mod` открывает только PR `[SECURITY]` для уязвимых прямых зависимостей. Остальные зависимости поднимаются вручную (`task deps-outdated`, затем `go get <модуль>@<версия>` и `task tidy`), потому что каждая версия в `go.mod` становится минимальной для всех сервисов.

## Выпуск

Раздел `## [X.Y.Z] - <дата UTC>` и ссылки внизу `CHANGELOG.md` попадают в `main` через PR; когда CI на этом коммите зелёный, выпуск запускается кнопкой: Actions → `release` → Run workflow на `main` с `version: vX.Y.Z`. Тег и GitHub Release создаёт только этот workflow.

## Документы

- [Спецификация v0.1.0](docs/superpowers/specs/2026-12-20-pg-design.md)
- [Соглашения платформы](https://github.com/a1exv1/go-platform-template/blob/main/docs/platform/conventions.md) (репозиторий `go-platform-template`)
- [Решения (ADR)](docs/adr/); проверенный стек и риски — [ADR 0001](docs/adr/0001-verified-stack.md)
- [CHANGELOG](CHANGELOG.md)
