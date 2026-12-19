# 0001. Проверенный стек и найденные риски

Статус: принято · 2026-12-20

Проверено по первоисточникам 2026-12-20: исходники модулей из `proxy.golang.org` (`go mod download`), GitHub (теги, выпуски, issues), pkg.go.dev, спецификация OpenTelemetry semantic conventions на теге `v1.46.0`. Следующий агент эти пункты заново не проверяет, а сверяет только версии.

## Версии

| Зависимость | Версия | Дата | Роль в модуле |
|---|---|---|---|
| `github.com/jackc/pgx/v5` | v5.13.0 | 2026-11-11 | драйвер и пул; v6 нет (`proxy.golang.org` отвечает 404, ветки нет) |
| `github.com/a1exv1/go-platform-core` | v0.4.0 | 2026-12-19 | `lifecycle`, `health`, `config` |
| `go.opentelemetry.io/otel` (+ `metric`, `trace`) | v1.48.0 | 2026-12-03 | инструментирование через API |
| `go.opentelemetry.io/otel/semconv/v1.45.0` | из otel v1.48.0 | — | последний пакет semconv в Go; спецификация уже v1.46.0 (2026-12-14) |
| `github.com/testcontainers/testcontainers-go`, `.../modules/postgres` | v0.45.0 | 2026-11-05 | только подпакет `pgtest` |
| sqlc (генератор, не зависимость) | v1.31.1 | 2026-04-22 | совместимость исполнителя |
| PostgreSQL | 18 (по умолчанию в `pgtest`), 14–19 | — | pgx поддерживает 14+; у 19 вышел только 19.0, поэтому образ по умолчанию — `postgres:18-alpine` |

**Минимум pgx — v5.13.0.** До v5.12.0 открыты GHSA-j38q-h3ph-jjpq (SQL-инъекция в batch простого протокола) и GHSA-95fj-3fxw-g62g (обход `require_auth`/`channel_binding`). В v5.13.0 закрыта GHSA-w9rp-vfrh-q8vv (паника в `Rows.Values`). v5.12.0 и v5.13.0 есть только тегами, на странице GitHub Releases последняя — v5.11.0. Директива `go` у pgx — `1.25.0`, наша — `1.26`.

## pgx

1. **`pgxpool.Config`** (v5.13.0): `ConnConfig`, `BeforeConnect`, `AfterConnect`, `BeforeAcquire` (устарел, заменён `PrepareConn`), `PrepareConn`, `AfterRelease`, `BeforeClose`, `ShouldPing`, `MaxConnLifetime`, `MaxConnLifetimeJitter`, `MaxConnIdleTime`, `PingTimeout`, `MaxConns`, `MinConns`, `MinIdleConns`, `HealthCheckPeriod`.
   - Структуру нельзя собрать вручную: `NewWithConfig` паникует «config must be created by ParseConfig».
   - Умолчания `ParseConfig`: `MaxConns` = max(4, NumCPU), `MaxConnLifetime` 1h, `MaxConnIdleTime` 30m, `HealthCheckPeriod` 1m, разброс 0. `ConnectTimeout` без значения в пуле — 2 минуты.
   - Разброс времени жизни усекается до целых секунд: разброс меньше секунды равен нулю.
2. **`BeforeConnect` вызывается при каждом новом соединении** и получает копию `ConnConfig`: в ней можно менять `User` и `Password`, они действуют и на запасные адреса (`Fallbacks` хранят только хост, порт и TLS). Это точка поставщика учётных данных.
   - При фоновом пополнении пула (`MinConns`) хук получает `context.Background()` с таймаутом 1 минута ([pgx#2545](https://github.com/jackc/pgx/issues/2545), открыт, поведение признано нормой). Зависимости поставщика передаются замыканием, а не через ctx.
   - Ошибка `AfterConnect` закрывает соединение и проваливает его создание.
3. **`NewWithConfig` не делает сетевого I/O** и не возвращает ошибок соединения. Он запускает горутину пополнения и периодической проверки, которую гасит `Close`. Проверка связи — `Ping` или `Acquire`.
4. **`Pool.Close` блокируется, пока все занятые соединения не вернутся в пул.** Варианта с контекстом нет. Поэтому `Stop` вызывает `Close` в горутине и возвращается по `ctx.Done()`. Утёкший `Rows` или `Conn` подвешивает `Close` навсегда: это видно по невыходу горутины, а не по ошибке.
5. **Переменные libpq выключить нельзя.** `pgconn.ParseConfig` сливает умолчания, окружение (`PGHOST` … `PGREQUIREAUTH`, `PGAPPNAME`, `PGOPTIONS`, `PGTZ`, `PGTARGETSESSIONATTRS`, `PGSERVICE`, `PGPASSFILE` и др.) и строку подключения; ключи, которых нет в строке, берутся из окружения. Умолчания читают `~/.pgpass`, `~/.pg_service.conf`, `~/.postgresql/{postgresql.crt,postgresql.key,root.crt}` (если файлы есть), имя пользователя ОС. `ParseConfigOptions` окружение не отключает, `pgxpool.ParseConfigWithOptions` нет.
   - Нейтрализуется явными ключами: пустые значения пишутся в кавычках (`passfile=''`, `options=''`, `target_session_attrs=any`); пустое значение без кавычек съедает следующий ключ. `RuntimeParams` после разбора можно заменить целиком.
   - **`PGSERVICE` нейтрализовать нельзя:** с ним `ParseConfig` читает файл сервиса и падает, если сервиса нет, даже на полностью явной строке; `service=''` даёт ту же ошибку. Это ограничение записано в README.
6. **Трейсинг.** `ConnConfig.Tracer` (`pgx.QueryTracer`); остальные интерфейсы определяются приведением типа: `BatchTracer`, `CopyFromTracer`, `PrepareTracer`, `ConnectTracer`, в пуле `pgxpool.AcquireTracer` и `ReleaseTracer` (у последнего нет ctx). Есть `multitracer.New`. `BEGIN`, `COMMIT`, `ROLLBACK`, `SAVEPOINT` идут через `Exec` и попадают в `QueryTracer`. Разбора `-- name:` в pgx нет.
7. **Свои типы.** `Conn.LoadTypes` (с v5.7.0) и `TypeMap().RegisterTypes` в `AfterConnect`. Общий для соединений кеш `*pgtype.Type` недопустим: `EnumCodec` не потокобезопасен ([pgx#2183](https://github.com/jackc/pgx/issues/2183)), OID на разных серверах разные. Поэтому типы загружаются на каждое соединение, кеш принадлежит соединению пула; глобального нет. `AfterConnect` должен уложиться в 60 секунд фонового подключения.
8. **Транзакции.** `TxOptions{IsoLevel, AccessMode, DeferrableMode, BeginQuery, CommitQuery}`. ctx `Begin` влияет только на `BEGIN`: автоотката по отмене нет. Вложенный `tx.Begin` — `SAVEPOINT sp_N`. Интерфейс `pgx.Tx` исключён из гарантий semver (могут добавляться методы); в v5.12.0 так расширили `BatchResults`. `pgx.Tx` не потокобезопасен.
   - **Откат с отменённым ctx** ничего не отправляет: `Exec` сразу возвращает ошибку, соединение уничтожается (`conn.die`), сервер откатывает транзакцию при разрыве. Транзакция не висит, но соединение теряется. Поэтому откат и фиксация идут с `context.WithoutCancel` и своим таймаутом.
   - `Commit` транзакции в состоянии ошибки возвращает `pgx.ErrTxCommitRollback`.
9. **Ошибки.** `*pgconn.PgError.Code` (SQLSTATE). Констант кодов в pgx нет; `pgerrcode` выходит только псевдоверсиями, поэтому два нужных кода (`40001`, `40P01`) объявлены в модуле.
10. **Статистика пула** `Pool.Stat()`: `AcquiredConns`, `IdleConns`, `ConstructingConns`, `TotalConns`, `MaxConns`, накопительные `AcquireCount`, `AcquireDuration`, `CanceledAcquireCount`, `EmptyAcquireCount`, `EmptyAcquireWaitTime`, `NewConnsCount`, `MaxLifetimeDestroyCount`, `MaxIdleDestroyCount`.

## OpenTelemetry: своя реализация вместо otelpgx

- **Semconv БД:** спаны стабильны с v1.33.0, у PostgreSQL отдельная стабильная страница. Обязателен `db.system.name=postgresql`; при ошибке — `db.response.status_code` (SQLSTATE) и `error.type`; рекомендованы `db.query.summary`, `db.query.text`, `db.namespace` (`{database}|{schema}`), `server.address`, `server.port` (если порт нестандартный). `db.operation.name` и `db.collection.name` не извлекаются из текста запроса. Имя спана — `{db.query.summary}`, иначе `{db.operation.name} {target}`, иначе `{target}`, иначе `postgresql`. `db.query.summary` по спецификации берётся из хуков приложения: имя запроса sqlc подходит (пример спецификации — `get user by id`).
- **Метрики:** `db.client.operation.duration` стабильна (секунды, рекомендуемые границы гистограммы `[0.001 … 10]`). Метрики пула — статус Development: `db.client.connection.count` (`state` = `idle`/`used`), `.limit` (в v1.45 переименован из `.max`), `.idle.min`, `.pending_requests`, `.timeouts`, `.create_time`, `.wait_time`, `.use_time`; обязателен `db.client.connection.pool.name`. В `semconv/v1.45.0/dbconv` есть готовые инструменты.
- **`github.com/exaring/otelpgx` v0.14.0** (2026-12-03) живой, по графу не тяжелее своего кода (только OTel API), но отстаёт от стабильной semconv: нет `db.query.summary`, `db.response.status_code`, `error.type`; `db.operation.name` извлекается из SQL; получение соединения и подключение пишутся в ту же гистограмму операций; метрики пула — `pgxpool.*`; текст запроса пишется по умолчанию. Исправления ждут ревью месяцами. В `go.opentelemetry.io/contrib` инструментации pgx нет; `sqlc-pgx-monitoring` на semconv v1.26; `otelsql` — только `database/sql`.
- **Решение:** свой трейсер на `pgx`-интерфейсах и OTel API, semconv `v1.45.0`. Перейти на `v1.46.0` при выходе пакета в otel-go: разница для БД — только рекомендуемые границы гистограммы, они заданы в модуле явно.

## sqlc

`DBTX` для `pgx/v5`: `Exec`, `Query`, `QueryRow`, плюс `CopyFrom` при `:copyfrom` и `SendBatch` при `:batch*`. `New(db DBTX)`, `WithTx(tx pgx.Tx)`. Константа запроса начинается строкой `-- name: GetAuthor :one`, и этот комментарий уходит на сервер: имя запроса берётся из первой строки SQL. Исполнитель модуля обязан иметь все пять методов; `*pgxpool.Pool` и `pgx.Tx` им удовлетворяют.

## Менеджеры транзакций (идеи, не зависимости)

- `avito-tech/go-transaction-manager` v2.0.5: виды распространения (`Required`, `Nested` через savepoint, `Mandatory`, `Never`, `RequiresNew` — второе соединение и риск взаимоблокировки на малом пуле), ключ ctx на экземпляр, откат и повторная паника. Хуков после фиксации нет (issue #22 закрыт без реализации). Откат идёт тем же, возможно отменённым, ctx. Получатель транзакции возвращает `nil`, если тип не совпал.
- `Thiht/transactor`: ключ-указатель на экземпляр, вложенность — всегда savepoint. `aneshas/tx`: вложенный вызов берёт новое соединение — пример того, чего делать нельзя.
- Перенимаем: ключ ctx на экземпляр, присоединение по умолчанию и savepoint по запросу, откат с повторной паникой. Не перенимаем: откат отменённым ctx, `RequiresNew`, `nil` вместо ошибки.

## Очереди задач и outbox: нужна родная `pgx.Tx`

| Библиотека | Версия | Тип транзакции для постановки |
|---|---|---|
| River (`riverpgxv5`) | v0.51.3 | `Client[pgx.Tx].InsertTx(ctx, tx pgx.Tx, …)`; пул и `*pgxpool.Conn` не подходят |
| gue | v5.9.0 | `EnqueueTx(…, adapter.Tx)` из `pgxv5.NewTx(pgx.Tx)` |
| watermill-sql | v4.1.5 | `sql.TxFromPgx(pgx.Tx)` |
| nikolayk812/pgx-outbox | v0.0.2 | `pgx.Tx` или `*sql.Tx` |
| neoq | v0.72.2 | вставки в чужую транзакцию нет |

Требование «родная транзакция из контекста» подтверждено. `InsertTx` River работает и внутри savepoint: сам `Commit` не вызывает. Риск — сторонний код, вызвавший `Commit` или `Rollback` на полученной транзакции, — закрыт в дизайне.

## testcontainers и размещение `pgtest`

- API v0.45.0: `postgres.Run(ctx, image, opts…)`, `WithDatabase`/`WithUsername`/`WithPassword`, `BasicWaitStrategies()`, `ConnectionString(ctx, args…)` (без `sslmode`), `Snapshot`/`Restore` (шаблонные базы; `Snapshot` требует отсутствия подключений, `Restore` делает `DROP DATABASE … WITH (FORCE)`, с базой `postgres` не работает), `testcontainers.CleanupContainer(tb, ctr)`. Без зарегистрированного драйвера `database/sql` модуль выполняет SQL через `docker exec psql`.
- **Замер графа.** Временный модуль с пакетом `pg` (core, pgx, OTel API) и потребитель, импортирующий только `pg`:

| Вариант | Модулей в графе потребителя (`go list -m all`) | `go.mod`/`go.sum` потребителя | Собирается пакетов |
|---|---|---|---|
| testcontainers нигде нет | 29 | 21 / 45 строк | 233 |
| `pgtest` — подпакет с testcontainers | 70 | 21 / 45 строк | 233 |
| testcontainers только в `*_integration_test.go` | 70 | 21 / 45 строк | 233 |

  В плюс 41 модуле — docker, moby, containerd, gopsutil, `logrus`, `otelhttp`; они не собираются и не попадают в `go.sum` потребителя, но поднимают минимальные `golang.org/x/sync` (v0.22.0 → v0.24.0) и `golang.org/x/text` (v0.41.0 → v0.43.0). В графе самого модуля `pg` появляется `google.golang.org/grpc` v1.67.0 (ребро `containerd/errdefs/pkg` → grpc), в сборку он не попадает.
- **Вывод:** отдельный модуль `pgtest` граф потребителя не уменьшает, пока интеграционные тесты самого `pg` используют testcontainers, а без него их не запустить в общем CI. По критерию ADR 0006 шаблона вынос оправдан пунктом «добавляет внешние модули, не нужные остальным», но цена, которую этот пункт защищает, всё равно платится. Решение о размещении и об исключении для графа модулей — в спецификации.

## Найдено сверх задания

1. `PGSERVICE` в окружении процесса ломает или подменяет конфиг (п. 5).
2. Утечка `Rows` или занятого соединения вешает `Pool.Close`; `Stop` ограничен ctx, но горутина остаётся.
3. Разброс времени жизни меньше секунды не работает.
4. `ConnectTimeout` по умолчанию 2 минуты: сломанная сеть держит `Start` и рост пула. Модуль задаёт своё умолчание.
5. **`MaxConns` pgx по умолчанию — max(4, `runtime.NumCPU()`):** в контейнере это ядра узла, а не лимит пода. С Go 1.25 `runtime.GOMAXPROCS(0)` по умолчанию учитывает квоту CPU cgroup (godoc `runtime`, раздел о `GOMAXPROCS`; отключается `GODEBUG=containermaxprocs=0`, по умолчанию для языковой версии ≤ 1.24). Модуль берёт max(4, `GOMAXPROCS(0)`).
6. **TLS узнаётся без затрат:** `PgConn().Conn()` возвращает `net.Conn`; при TLS это `*tls.Conn`. Так `Start` замечает тихий откат `prefer` на открытый текст.
7. Метрики пула в semconv — Development: имена могут измениться, это записано в README.
8. `pgx.Tx` может получить новые методы вне semver: обёртка транзакции в модуле встраивает интерфейс, а не перечисляет методы.
