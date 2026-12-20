# Changelog

Формат — [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/), версии — [SemVer](https://semver.org/lang/ru/).

## [Unreleased]

### Изменено

- Общий CI `go-platform-ci` поднят с `v0.6.0` до `v0.7.0`: общая задача `generate`, настраиваемый срок интеграционных тестов, `.go-arch-lint.yml` в эталоне `.gitignore`. Код модуля и `go.mod` это обновление не затрагивает.
- Общий CI `go-platform-ci` поднят с `v0.7.0` до `v0.8.1`: аннотации замечаний линтера даёт `lint-report`, скачивание инструментов печатает размер и итог, Renovate прибирает `go.sum` вложенных модулей (`gomodTidyAll`).
- Общий CI `go-platform-ci` поднят с `v0.5.0` до `v0.6.0`: линтер проверяет файлы с тегом `integration`, запрещён `http.DefaultServeMux`, `release-check` ждёт конца CI на коммите, итоговая задача `ci-ok` идёт на `ubuntu-slim`. Код модуля и `go.mod` это обновление не затрагивает.
- Renovate читает модуль `examples/` пресетом `go-platform-ci`: локальный `customManagers` из `renovate.json` и строка `run.build-tags` из `.golangci.local.yml` убраны — это теперь умолчания общего CI.

### Что сделать руками

Ничего.

## [0.1.1] - 2026-12-20

### Исправлено

- Запросы `AfterConnect` больше не получают в спанах и метриках `db.operation.name=BEGIN`, когда новое соединение открывает `BEGIN`.
- `DB.Start` при ошибке ждёт закрытия пула не дольше своего `ctx`: соединение, взятое из `Pool()` до `Start`, больше не блокирует запуск.
- `pgtest`: служебные соединения (миграция шаблона, `Config`, `DB`) больше не читают переменные `PG*`, кроме `PGSERVICE` и `PGSERVICEFILE`.
- `StatementTimeout` округляется вверх до миллисекунд: значение меньше 1 ms раньше отключало ограничение.

### Зависимости

- `golang.org/x/crypto` v0.59.0 (GO-2026-5932 в `openpgp`; модуль этот пакет не вызывает), `golang.org/x/sync` v0.25.0, `golang.org/x/text` v0.44.0. Они становятся минимальными версиями для сервисов, подключающих `pg`.

### Что сделать руками

Ничего.

## [0.1.0] - 2026-12-19

Первая версия. Требует `github.com/a1exv1/go-platform-core` v0.4.0, `github.com/jackc/pgx/v5` v5.13.0, Go 1.26.

### Добавлено

- Пакет `pg`:
  - `Config` (поля и переменные окружения — в README), `Config.Validate`. Переменные libpq и файлы `~/.pgpass`, `~/.postgresql/*` не влияют на подключение; заданные `PGSERVICE`/`PGSERVICEFILE` дают ошибку `New` с именем переменной.
  - `New(cfg, opts...) (*DB, error)` — пул без сетевого I/O. `*DB` реализует `lifecycle.Component` (`Start` — `Ping` и предупреждение о соединении без TLS; `Stop` — закрытие пула с дедлайном) и `health.Checker` (`Name`, `Check` — `Ping` и последняя попытка соединения; регистрировать как `health.Optional()`).
  - `DB.Pool() *pgxpool.Pool` — родной пул.
  - Опции `WithLogger`, `WithTracerProvider`, `WithMeterProvider`, `WithName`, `WithCredentials`, `WithTypes`, `WithQueryText`, `WithTxFinishTimeout`, `WithPoolConfig`.
  - Учётные данные: `Credentials`, `CredentialsFunc` — поставщик вызывается при каждом новом соединении.
  - Транзакции через контекст: `DB.Do`, `DB.Transactor(opts...) *Transactor`, `Transactor.Do`; опции `TxIsolation`, `TxReadOnly`, `TxSavepoint`, `TxRetry`; `DB.AfterCommit`, `DB.Detach`.
  - Исполнитель и транзакция из контекста: интерфейс `Executor` (методы sqlc `DBTX` для pgx/v5), `DB.Executor`, `DB.Tx`.
  - Ошибки `ErrTxOptionsConflict`, `ErrTxDone`, `ErrTxOwned`.
  - Трейсы (spans kind client, имя — из комментария sqlc) и метрики по semantic conventions v1.45.0: `db.client.operation.duration`, `db.client.connection.*`, `platform.pg.tx.retries`. Лог медленных запросов (`SlowQueryThreshold`).
- Пакет `pgtest`: `Start`, `Server.Close`, `Server.Config`, `Server.DB`, `Server.AdminConfig`; опции `WithImage` (по умолчанию `postgres:18-alpine`), `WithMigrate`. Каждый тест получает свою базу из мигрированного шаблона.
- Модуль `examples/` с рецептом «задача River в той же транзакции».

### Что сделать руками

Ничего.

[Unreleased]: https://github.com/a1exv1/go-platform-pg/compare/v0.1.1...HEAD
[0.1.1]: https://github.com/a1exv1/go-platform-pg/releases/tag/v0.1.1
[0.1.0]: https://github.com/a1exv1/go-platform-pg/releases/tag/v0.1.0
