# Разработка

## Распределение работы

- RosiaAI - архитектура, контракты, интеграция, web и CI/CD;
- OpazDurov - Python workers, адаптеры, документы, parser и ingestion;
- Sypher - Go API, PostgreSQL, orchestration, entity resolution и связи.

До параллельной работы команда фиксирует только границы: OpenAPI, JSON Schema сообщений, формат manifest, миграции и правила владения данными.

## Порядок первой итерации

Состав первого вертикального среза зафиксирован в [плане MVP](02-mvp-and-plan.md#первый-вертикальный-срез). До начала параллельной работы команда согласует OpenAPI, JSON Schema сообщений, ingest-контракт и первую миграцию. Затем каждый участник реализует свою часть одного и того же сценария, а не отдельный изолированный слой будущей платформы.

После завершения среза на fixture он повторяется с ICIJ, а затем с KASE. Не нужно заранее писать все таблицы, адаптеры или весь интерфейс.

## Порядок изменения контрактов

1. Описать изменение в OpenAPI или JSON Schema.
2. Обновить пример в `contracts/examples` и проверить его по схеме.
3. Перегенерировать Go- и TypeScript-код, если изменился OpenAPI.
4. Добавить совместимую реализацию producer.
5. Обновить consumer.
6. Переключить использование.
7. Удалить старую версию только после проверки.

Сгенерированные файлы фиксируются в репозитории, не редактируются вручную и проверяются повторной генерацией в CI. JSON Schema не генерируют предметную логику или модели базы: они проверяют переносимую форму сообщений. Критические изменения сообщений получают новую версию routing key или schema. Физическая схема базы меняется только миграцией.

## Начало работы

Нужны Go 1.27, Python 3.15, `uv`, Node.js 24, pnpm 11, GNU Make и Docker Compose для локальной PostgreSQL 18. Точные версии и допустимые обновления определяются файлами toolchain проекта.

Команды выполняются из корня репозитория, каждый компонент - в отдельном терминале. Корневой `.env.example` служит каталогом настроек. Значения передаются через shell, Compose или среду запуска; автоматическая загрузка `.env` не является частью runtime.

Для запуска API обязательны `POSTGRES_DSN` и параметры S3. Команды ниже используют тестовую PostgreSQL на `localhost:5433` и MinIO на `localhost:9002`. После остановки API эти сервисы можно остановить из `apps/api` командами `docker compose -f docker-compose.test.yaml stop postgres-test` и `docker compose -f ../../workers/docker-compose.test.yaml stop minio-test`.

Для сценария с evidence создайте в MinIO бакет `graphx-local-artifacts` и укажите его же в настройках worker и consumer.

### Windows (PowerShell): запуск

```powershell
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
# Отдельный publisher process; PostgreSQL и RabbitMQ должны быть доступны
cd apps/api
$env:POSTGRES_DSN = "postgres://test_user:test_password@localhost:5433/graphx_test?sslmode=disable"
$env:RABBITMQ_URL = "amqp://graphx:change-me@localhost:5672/graphx"
go run ./cmd/publisher
```

```powershell
cd workers
uv sync
uv run graphx-source-worker --check
```

```powershell
cd apps/web
pnpm install --frozen-lockfile
pnpm dev
```

### Linux: запуск

```bash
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
# Отдельный publisher process; PostgreSQL и RabbitMQ должны быть доступны
cd apps/api
export POSTGRES_DSN='postgres://test_user:test_password@localhost:5433/graphx_test?sslmode=disable'
export RABBITMQ_URL='amqp://graphx:change-me@localhost:5672/graphx'
go run ./cmd/publisher
```

```bash
# Проверка RabbitMQ mandatory routing, persistent delivery и publisher confirm
cd apps/api
export RABBITMQ_URL='amqp://graphx:change-me@localhost:5672/graphx'
go test ./internal/platform/rabbitmq -run '^TestConfirmPublisherWithRabbitMQ$' -count=1
```

```bash
cd workers
uv sync
uv run graphx-source-worker --check
```

```bash
cd apps/web
pnpm install --frozen-lockfile
pnpm dev
```

## Базовая проверка

Запускаются только проверки затронутых компонентов. Если тестов для изменения ещё нет, достаточно сборки, линтера и короткой ручной проверки.

### Windows (PowerShell): проверка

```powershell
cd apps/api
make check

cd ../../workers
uv run ruff format --check .
uv run ruff check .
uv run mypy
uv run pytest

cd ../apps/web
pnpm check
pnpm build
```

### Linux: проверка

```bash
cd apps/api
make check

cd ../../workers
uv run ruff format --check .
uv run ruff check .
uv run mypy
uv run pytest

cd ../apps/web
pnpm check
pnpm build
```

## Синтетический сценарий аналитических слоёв графа (#47)

Из `apps/web` запустите `pnpm test:run tests/InvestigationGraphPage.spec.ts -t "демо #47"`.
Сценарий монтирует Vue-приложение с синтетическими HTTP-ответами и не требует
внешних источников. Две персоны связаны ролями с одной организацией. Сценарий
проверяет фактические рёбра при первом открытии графа, включает слой вычисленных
связей и проходит от правила через опорный факт до утверждения источника и
общего просмотра доказательства. Затем он отдельно включает гипотезы и
проверяет ограничение по времени и сохранение состава узлов.

## Fixture E2E перед подключением ICIJ

Перед подключением адаптера ICIJ (#27) запустите сквозную проверку fixture (#25).
Подготовьте Docker Compose 2.24.4 или новее, локальный Chromium, Chrome или Edge
и toolchain проекта. Один раз загрузите зависимости и образы. Выполните из корня:

```text
docker compose -f testdata/e2e/compose.yaml pull
cd apps/api
go mod download
go install -tags="no_azuresql no_clickhouse no_libsql no_mssql no_mysql no_sqlite3 no_vertica no_ydb" github.com/pressly/goose/v3/cmd/goose@v3.29.0
cd ../web
pnpm install --frozen-lockfile
cd ../../workers
uv sync --locked
```

Из `workers` выполните команду, передав имя программы из `PATH` или полный путь:

```text
uv run --locked --offline python tools/fixture_e2e.py --browser chromium
```

После подготовки прогон использует локальные образы и кеши. Compose создаёт
отдельный проект со случайными портами на loopback для PostgreSQL, RabbitMQ и MinIO.
Проверка поднимает Go API, publisher, consumer и Python worker и открывает собранный
Vue в headless-браузере.
Она применяет штатные миграции к чистой базе и очищает окружение при завершении.

Проверяются запуск через форму, provenance от claim до исходных байтов через Go API,
`not_found`, частичный отказ, повтор command и result без повторной записи и поздний
результат с `applied = false`. Для частичного отказа добавляется тестовая регистрация
второго fixture-источника. Для позднего результата тест задаёт состояние отмены в
изолированной базе между завершением worker и запуском consumer. Тест получает
идентификатор claim из базы для вызова evidence API. В Vue проверяются состояния
источников, раскрытие найденных записей и просмотр доказательства с действием загрузки оригинала.

Для проверки карточки сущности скрипт создаёт двух кандидатов разного качества.
В браузере он проходит от формы до выбора кандидата, а затем повторяет путь
с вариантом «Ни один кандидат не подходит». В обоих случаях он открывает карточку,
проверяет исходное значение и locator, скачивает оригинал и повторно открывает
карточку из сохранённой проверки. В изолированном MinIO скрипт имитирует
повреждение оригинала и проверяет сообщение у доказательства и доступность карточки.

Добавьте `--icij`, чтобы после Fixture E2E запустить тот же контур с production-регистрацией
ICIJ и синтетическим ZIP. Проверка проходит от формы до исходных строк двух одноимённых Officer.
После сохранения записей повторно открывает расследование, подтверждает компанию и персону,
проверяет один открытый review с кандидатами по имени, повтор доставки и неизменность доказательств.
Ручное решение возвращает браузер к статусу и даёт переход к карточке сущности.
Прогон сверяет ZIP-артефакт и claim с CSV-локатором,
проверяет `not_found`, восстановление после недоступности снимка через новую попытку и доставку
результата с неверным digest в event DLQ. Ручное обновление официального снимка запускается отдельно.

### Демо ICIJ с сохранённой записью и официальным снимком

1. Примените миграции и [подготовьте ICIJ](../workers/README.md#icij-offshore-leaks). Для ручного smoke используйте отдельное локальное окружение и `uv run --locked graphx-icij-refresh`.
2. Откройте активное расследование с ранее сохранённой записью ICIJ или запустите первичный поиск, выбрав ICIJ и имя `Sigmundur David Gunnlaugsson`. Штатная миграция добавляет таблицу подтверждений, поэтому сохранённую запись в активном расследовании можно проверить сразу. Для терминального расследования создайте новое с теми же параметрами поиска на подготовленном локальном снимке.
3. В списке результатов откройте доказательство для `Officer` `12161442`. Сверьте исходные поля, локатор `nodes-officers.csv`, оригинал ZIP и ссылку атрибуции International Consortium of Investigative Journalists. [Карточка ICIJ](https://offshoreleaks.icij.org/nodes/12161442).
4. Выберите «Персона» и укажите сведения ICIJ о человеке и его связи с WINTRIS INC. Откройте появившуюся проверку. Выберите кандидата только при достаточных сведениях о тождестве или выберите «Ни один кандидат не подходит» в чистом демо. После сохранения решения откройте сущность со страницы статуса. [Публикация ICIJ](https://www.icij.org/investigations/panama-papers/20160509-beyond-panama-secrecy-jurisdictions/).

## Live smoke источников

Для KASE из `workers` запустите сквозную проверку с двумя синтетическими PDF:

```text
uv run --locked python tools/fixture_e2e.py --browser <путь-к-Chromium> --kase
```

Для ручного smoke с официальными PDF добавьте `--kase-documents <каталог>`, подготовив
файлы по [инструкции KASE](../workers/README.md#публичные-документы-kase).
Оба прогона выбирают KASE в форме для организации, подтверждают её и проверяют enrichment,
временные поля, локаторы и скачивание оригиналов из изолированного хранилища.

При подключении источника добавьте синтетические fixture/parser/mapper tests в обычный `pytest`. Для ICIJ отдельная проверка внешней доступности запускается через workflow **Live source smoke** или из каталога `workers`:

```text
uv run --locked --no-dev python -m graphx_workers.entrypoints.icij_smoke
```

Команда печатает JSON с диагностикой и возвращает код 1 при сбое. Планировщик GitHub запускает workflow с ветки по умолчанию. [Эксплуатация проверки](14-quality-security-operations.md#состояние-внешних-источников).

## Обязательный CI

Обычный pull request запускает `.github/workflows/ci.yml`. Jobs `Go`, `Python`, `Web` и `PostgreSQL` независимы и выполняются параллельно; workflow не использует path-фильтры, credentials внешних источников, live source smoke или deployment.

Локальные эквиваленты jobs:

```bash
cd apps/api
make check
make test-race

cd ../../workers
uv sync --locked
uv run --locked ruff format --check .
uv run --locked ruff check .
uv run --locked mypy
uv run --locked pytest
uv run --locked python tools/integrationtest.py

cd ../apps/web
pnpm install --frozen-lockfile
pnpm check
pnpm build

cd ../api
make test-integration
```

В Go job команда `make test-race` получает адрес изолированного RabbitMQ. Интеграционный тест publisher проверяет persistent delivery, ACK, NACK при переполнении очереди, mandatory return без binding и повторную отправку с той же идентичностью. Тест consumer использует `GRAPHX_RESULT_RABBITMQ_TEST_URL` и проверяет повторную доставку при временном сбое, ACK и передачу результата с неверным digest в DLQ.

CI до восстановления кеша проверяет наличие `go.sum`, `uv.lock` и `pnpm-lock.yaml`, а после проверок требует отсутствие tracked-изменений и неожиданных untracked-файлов. Python job поднимает изолированные RabbitMQ 4.2 и MinIO, собирает production worker image через `uv sync --locked`, проводит command→result через сам контейнер и проверяет confirm/ACK, broker NACK, потерю AMQP-соединения до confirm, межпроцессный claim, repeat delivery, concurrency, graceful shutdown, immutable conditional upload, streaming download, conflict и обязательное versioning. После проверки тестовое окружение всегда удаляется. OpenAPI lint входит в `pnpm check`; Go- и TypeScript-генераторы повторно обрабатывают единый `contracts/openapi.yaml` и проверяют ключевую форму generated-типов. Прямой push в `develop` разрешён и запускает полный CI. В `main` изменения попадают только через Pull Request после обязательных checks `Go`, `Python`, `Web` и `PostgreSQL`.
