# go-platform-pg

Модуль платформы `go-platform` для PostgreSQL на [pgx v5](https://github.com/jackc/pgx): пул как `lifecycle.Component` и `health.Checker`, конфиг по контракту платформы, сменяемые учётные данные через поставщика, транзакции через контекст, трейсы и метрики OpenTelemetry, тестовые хелперы на testcontainers.

> Модуль в разработке: первый выпуск — `v0.1.0`. До него API не зафиксирован.

## Установка

```sh
go get github.com/a1exv1/go-platform-pg@latest
```

Требуется Go 1.26 или новее.

## Документы

- [Спецификация](docs/superpowers/specs/2026-12-20-pg-design.md)
- [Соглашения платформы](https://github.com/a1exv1/go-platform-template/blob/main/docs/platform/conventions.md) (репозиторий `go-platform-template`)
- [Решения (ADR)](docs/adr/)
- [CHANGELOG](CHANGELOG.md)
