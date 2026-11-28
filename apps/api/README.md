# GraphX API

Стартовая структура модульного монолита на Go. API владеет HTTP, orchestration, PostgreSQL business state, ingestion результатов workers, entity resolution и read models.

## Архитектура каталогов

Целевая структура Go-приложения:

```text
apps/api/
├── cmd/
│   ├── api/                 запуск HTTP API
│   ├── consumer/            обработка результатов workers
│   └── publisher/           публикация transactional outbox в RabbitMQ
└── internal/
    ├── contractjson/         строгий I-JSON/JCS boundary общих контрактов
    ├── investigations/      жизненный цикл и этапы расследования
    ├── orchestration/       source jobs, повторы и частичный результат
    ├── ingestion/           приём artifacts, records и claims
    ├── resolution/          кандидаты, reviews и решения о совпадениях
    ├── knowledge/           entities, claims и фактические relationships
    ├── readmodels/          status, evidence, graph и timeline DTO
    └── platform/
        ├── config/          чтение и проверка настроек
        ├── api/
        │   ├── generated/   generated HTTP models, server interface и Gin adapter
        │   ├── handlers/    health и ручные реализации бизнес-операций
        │   ├── middlewares/ HTTP middleware
        │   └── router/      HTTP server и регистрация маршрутов
        ├── logging/         настройка структурированных логов
        ├── repository/
        │   └── postgres/    pgx pool и реализации хранилищ
        ├── rabbitmq/        publisher, consumer и transport concerns
        └── objectstore/     работа с MinIO/S3
```

Каталоги добавляются по мере реализации соответствующего модуля.

### Точки запуска

- `cmd/api` собирает зависимости и запускает HTTP-сервер;
- `cmd/consumer` принимает completed/failed результаты workers из RabbitMQ, проверяет контракты и сохраняет их вместе с бизнес-эффектами в PostgreSQL одной транзакцией. Для запуска нужны настройки PostgreSQL, RabbitMQ и S3/MinIO.
- `cmd/publisher` выбирает сообщения только из `outbox_messages`, публикует постоянные сообщения и фиксирует отправку после RabbitMQ confirm. После подтверждения он читает состояние связанного задания и расследования, чтобы выполнить условный переход задания в `queued`; `source_jobs` не используется как очередь публикации.

### Предметные модули

- `investigations` владеет состояниями и этапами расследования;
- `orchestration` владеет `source_jobs`, планированием попыток, частичным результатом и правилами повторов;
- `ingestion` проверяет результат worker и преобразует переносимые records и claims в сохраняемые данные;
- `resolution` формирует кандидатов, reviews и обратимые решения о сопоставлении;
- `knowledge` владеет каноническими сущностями, утверждениями и фактическими связями;
- `readmodels` собирает DTO для API.

`contractjson` не является предметным модулем или инфраструктурным adapter. Это узкая общая граница машиночитаемых контрактов: она проверяет исходные JSON bytes на однозначность и совместимость с I-JSON, ограничивает точные целые безопасным диапазоном IEEE 754 и выполняет RFC 8785 canonicalization. Пакет не импортирует `platform` или предметные модули; `platform/rabbitmq` и `ingestion` зависят от него в одном направлении.

### Platform

`platform` содержит технические адаптеры и не владеет бизнес-правилами. Здесь находятся детали Gin, `pgx`, RabbitMQ, MinIO, конфигурации и логирования.

Например, решение о следующей попытке задания относится к `orchestration`, а публикация подготовленного сообщения и ожидание publisher confirm - к `platform/rabbitmq`. Интерфейс хранилища объявляется рядом с использующим его предметным модулем, реализация через `pgx` находится в `platform/repository/postgres`, а связывание выполняется в `cmd`.

### Правила зависимостей

- предметные модули не импортируют Gin, `pgx`, RabbitMQ SDK или MinIO SDK;
- `platform` может импортировать предметные модули для реализации их интерфейсов;
- `cmd` может импортировать и модули, и `platform`, потому что собирает приложение;
- один модуль не меняет таблицы и состояние другого в обход его операций;
- межмодульный вызов проходит через явно названный сервис или интерфейс;
- каталоги `common`, `shared`, `helpers` и `utils` не создаются без конкретной общей ответственности.

## Куда добавлять код

| Задача                                      | Каталог                                 |
| ------------------------------------------- | --------------------------------------- |
| Новый HTTP handler                          | `internal/platform/api/handlers`        |
| Gin router или health endpoint              | `internal/platform/api/router`          |
| HTTP middleware                             | `internal/platform/api/middlewares`     |
| Сгенерированный HTTP transport              | `internal/platform/api/generated`       |
| Строгий I-JSON/JCS decode общих контрактов   | `internal/contractjson`                  |
| SQL-реализация предметного хранилища        | `internal/platform/repository/postgres` |
| Публикация или получение RabbitMQ-сообщения | `internal/platform/rabbitmq`            |
| Работа с объектом MinIO                     | `internal/platform/objectstore`         |
| Переход состояния расследования             | `internal/investigations`               |
| Retry и состояние source job                | `internal/orchestration`                |
| Проверка ingest-результата                  | `internal/ingestion`                    |
| Решение о совпадении записей                | `internal/resolution`                   |
| Создание entity или relationship            | `internal/knowledge`                    |
| Сборка status, evidence, graph или timeline | `internal/readmodels`                   |

## Использование контрактов

Источником HTTP-контракта служит [`contracts/openapi.yaml`](../../contracts/openapi.yaml). Из него генерируются:

- Go-типы HTTP-запросов и ответов;
- серверный интерфейс операций;
- Gin-адаптер, который разбирает параметры и вызывает реализацию интерфейса.

Для этого используется `oapi-codegen` 2.8.2. Конфигурация находится в `apps/api/oapi-codegen.yaml`, а результат - в `internal/platform/api/generated/openapi.gen.go`. Сгенерированный файл не редактируется вручную и фиксируется в репозитории.

Health endpoints исключены из server generation и остаются ручными маршрутами корневого router. Generated adapter содержит бизнес-операции и регистрируется с `BaseURL: "/api/v1"`, поэтому служебный и бизнес-контуры не смешиваются.

Ручной `handlers.Handler` реализует generated `ServerInterface`. Генератор не создаёт прикладную логику, транзакции, SQL, outbox, переходы состояний или read models. Реальный handler преобразует transport-вызов в команду предметного модуля и возвращает DTO из OpenAPI.

Необязательные limits нормализуются методом `Handler.ResolveInvestigationLimits`. Defaults и deployment-максимумы берутся из `INVESTIGATION_DEFAULT_*` и `INVESTIGATION_MAX_*`; конфигурация не может расширить публичные границы OpenAPI. Defaults намеренно не записаны в OpenAPI, чтобы generated-клиенты продолжали считать поля optional.

Generated Gin adapter разбирает path, query и header parameters, но request body остаётся ответственностью ручного handler. Create-investigation boundary проверяет `application/json`, ограничивает тело 1 MiB и исполняет структурные правила `SubjectInput` и limits до передачи значений будущему предметному use case.

Команды из `apps/api`:

```bash
make generate-api
make check-api
```

`check-api` повторяет генерацию во временный файл, сравнивает committed output и проверяет сохранение union `SubjectInput`, optional limits, business routes и исключение health. Unit tests дополнительно защищают совпадение конфигурационных максимумов с OpenAPI. Общая `make check` включает обе проверки.

Схемы из `contracts/schemas/messages` и `contracts/schemas/ingestion` применяются на входной messaging/ingestion-границе:

- `internal/platform/rabbitmq` задаёт типизированные сообщения и выбирает схему по полю `type`;
- publisher должен проверять сформированную команду, а consumer - исходный JSON до применения результата;
- загруженный из object storage manifest должен проверяться по ingest-схеме до чтения его содержимого;
- `internal/ingestion` проверяет переносимую семантику результата: локальные ссылки, счётчики, temporal-правила, JCS digest и соответствие manifest;
- проверки актуальности попытки и состояния задания выполняются consumer/orchestration перед сохранением в PostgreSQL.

Transport-модели, schema registry и semantic validators проверяются общими fixtures. `cmd/publisher` сверяет сохранённые команды с JSON Schema и публикует их с RabbitMQ confirm. `cmd/consumer` сверяет исходные сообщения с JSON Schema, при необходимости читает manifest из S3/MinIO и применяет результат одной транзакцией.

Go-структуры RabbitMQ и ingest не генерируются из JSON Schema в MVP. Сложные условия схем удобнее выразить в transport-моделях и доменном коде явно, а соответствие контролировать тестами на общих примерах из `contracts/examples`.

OpenAPI определяет HTTP transport и используется для генерации. JSON Schema проверяется отдельно на RabbitMQ-границе; generated HTTP-типы не заменяют runtime-проверку сообщений и предметных инвариантов.

## Запуск и проверка

API использует только переменные окружения. Общий каталог переменных проекта и безопасные примеры находятся в корневом [`.env.example`](../../.env.example). Процесс API читает `APP_ENV`, `LOG_LEVEL`, `LOG_FORMAT`, `API_HTTP_ADDR`, `API_*_TIMEOUT`, `POSTGRES_*` и `INVESTIGATION_DEFAULT_*`/`INVESTIGATION_MAX_*`. `LOG_FORMAT` принимает `json` или `text`.

Файл `.env` сам по себе приложением не читается: значения передаются процессу через shell, Compose или среду запуска. `POSTGRES_DSN` обязателен для API и publisher; publisher также требует `RABBITMQ_URL`. Адрес HTTP-метрик задаётся через `PUBLISHER_METRICS_ADDR`; по умолчанию publisher слушает `127.0.0.1:9091`, endpoint — `/metrics`. Для сбора метрик из другого контейнера задайте доступный только внутри доверенной сети адрес, например `0.0.0.0:9091`. Метрики агрегируются по результату без UUID в labels; OpenMetrics exemplar и структурированный лог события связывают показатель с investigation, job и outbox message. Для локального smoke-запуска можно использовать тестовую PostgreSQL из `docker-compose.test.yaml`. Publisher по умолчанию ищет JSON Schema в `../../contracts/schemas` относительно `apps/api`; путь можно переопределить через `CONTRACTS_SCHEMA_DIR`.

Для запуска API также задаются `S3_ENDPOINT`, `S3_BUCKET_ARTIFACTS`, `S3_ACCESS_KEY` и `S3_SECRET_KEY`. Параметры региона, path style и таймаутов указаны в `.env.example`. `ARTIFACT_MAX_BYTES` ограничивает размер скачиваемого объекта (по умолчанию 100 MiB). На запрос artifact отдельно отводятся `S3_READ_TIMEOUT` на подготовку и проверку и `API_WRITE_TIMEOUT` на отправку ответа.

Для сценария с evidence создайте в MinIO бакет `graphx-local-artifacts` и укажите его же в настройках worker и consumer.

Команды ниже выполняются из корня репозитория после передачи переменных окружения процессу.

### Windows (PowerShell)

```powershell
# API
cd apps/api
$env:POSTGRES_DSN = "postgres://test_user:test_password@localhost:5433/graphx_test?sslmode=disable"
$env:S3_ENDPOINT = "http://localhost:9002"
$env:S3_BUCKET_ARTIFACTS = "graphx-local-artifacts"
$env:S3_ACCESS_KEY = "test_access"
$env:S3_SECRET_KEY = "test_secret_password"
docker compose -f docker-compose.test.yaml up -d --wait
docker compose -f ../../workers/docker-compose.test.yaml up -d --wait minio-test
make migrate-up
go run ./cmd/api
```

```powershell
# Go consumer результатов; нужны доступные RabbitMQ и S3/MinIO
cd apps/api
go run ./cmd/consumer
```

```powershell
# Проверки
cd apps/api
make check
```

### Linux

```bash
# API
cd apps/api
export POSTGRES_DSN='postgres://test_user:test_password@localhost:5433/graphx_test?sslmode=disable'
export S3_ENDPOINT='http://localhost:9002'
export S3_BUCKET_ARTIFACTS='graphx-local-artifacts'
export S3_ACCESS_KEY='test_access'
export S3_SECRET_KEY='test_secret_password'
docker compose -f docker-compose.test.yaml up -d --wait
docker compose -f ../../workers/docker-compose.test.yaml up -d --wait minio-test
make migrate-up
go run ./cmd/api
```

```bash
# Go consumer результатов; нужны доступные RabbitMQ и S3/MinIO
cd apps/api
go run ./cmd/consumer
```

```bash
# Проверки
cd apps/api
make check
make test-race
```

`make check` проверяет актуальность generated HTTP-кода, schemas и общих examples, затем запускает vet, build и unit tests. Усиленная команда `make test-race` запускается отдельно в Linux/CI либо в Windows-среде с `CGO_ENABLED=1` и установленным C-компилятором.

После ручного smoke-запуска тестовая база останавливается и удаляется из `apps/api` командой `docker compose -f docker-compose.test.yaml down -v`.

API предоставляет `/health/live` и `/health/ready` без префикса `/api/v1`. Liveness проверяет только работающий HTTP-процесс. Readiness с коротким timeout проверяет PostgreSQL и возвращает `503 application/problem+json`, если обязательная зависимость недоступна. Бизнес-маршруты находятся под `/api/v1`; generated route фиксирует transport-границу, но не считается реализацией use case.

## PostgreSQL и миграции

API использует прямой `pgxpool.Pool`; GORM и AutoMigrate не применяются. Пул создаётся при старте, проверяется через `Ping` и явно закрывается при остановке процесса. Конкретные repositories получают общий `DBTX` boundary, а многошаговые изменения выполняются через `Store.WithinTransaction`.

Единственный каталог миграций - [`db/migrations`](../../db/migrations). API не запускает миграции при старте. Из `apps/api` доступны отдельные команды:

```bash
make migrate-status
make migrate-up
make migrate-down
```

Сброс предназначен только для пустой локальной учебной БД и требует двух явных подтверждений:

```bash
APP_ENV=local CONFIRM_RESET=1 make migrate-reset-local
```

Версия goose закреплена в Makefile и migration image. Goose собирается только с PostgreSQL-драйвером; ненужные MVP-драйверы других СУБД исключены официальными build tags. Образ собирается из корня репозитория командой `make migrate-image`, запущенной в `apps/api`.

PostgreSQL integration tests отделены build tag `integration` и не требуют БД при обычном `go test ./...`. Команда `make test-integration` поднимает изолированную PostgreSQL 18 на порту `5433`, проверяет preinstalled и migration-owned пути `pg_trgm` и неизменяемость ownership-marker, fixture seed и его no-op Down при зависимых данных, границы версий 4/5/6, preflight любых active/inactive orphan projections и конкурентную блокировку projection DML на переходе 5→6, immutable artifact lineage из версии 7, конкурентные link/projection против revert, выполняет pgx- и migration integration tests и проверяет полный goose reset. После прогона удаляются тестовые контейнер и сеть; PostgreSQL хранит тестовые данные в `tmpfs`, который исчезает вместе с контейнером.

См. [архитектуру и структуру репозитория](../../docs/05-architecture.md) и [правила разработки](../../docs/15-development.md).
