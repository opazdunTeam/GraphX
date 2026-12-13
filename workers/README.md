# GraphX Workers

Единый Python-пакет получения и разбора внешних материалов.

## Целевая граница ответственности

После подключения RabbitMQ и object storage ответственность распределяется так:

- runtime принимает самодостаточную RabbitMQ-команду;
- adapter получает ответ источника и сначала сохраняет artifact в MinIO;
- parser/mapper возвращают versioned SourceRecord и Claim;
- runtime сохраняет крупный manifest в object storage и публикует completed result: inline либо со ссылкой на manifest;
- worker не подключается к PostgreSQL и не создаёт канонические Entity/Relationship.

## Структура модуля

```text
workers/
├── src/graphx_workers/
│   ├── contracts/       переносимые Pydantic-модели, JSON Schema boundary и семантика
│   ├── sdk/             стабильный API, доступный source adapters
│   ├── runtime/         lifecycle и упаковка результата в transport-сообщение
│   ├── sources/         source-specific client/parser/mapper/metadata/fixtures
│   ├── documents/       общие средства разбора документов
│   ├── normalization/   версионированные общие алгоритмы нормализации
│   ├── entrypoints/     тонкие точки запуска без прикладной логики
│   └── config.py        настройки процесса из окружения
└── tests/               contract, SDK, runtime и entrypoint tests
```

Направление зависимостей:

```text
entrypoints -> runtime -> sdk -> contracts
                     \-> contracts
sources/documents/normalization -> sdk + contracts
```

`contracts` не импортирует runtime, SDK или конкретные adapters. `sdk` не содержит RabbitMQ-,
MinIO- или HTTP-реализаций: он объявляет только модели и capability-протоколы. `runtime`
связывает инфраструктурные реализации с adapters и единолично формирует transport result.
Пакеты конкретных источников не импортируются друг другом.

Владельцы операций:

| Операция | Владелец |
| --- | --- |
| Разбор RabbitMQ envelope и проверка JSON Schema | `runtime` с моделями из `contracts` |
| HTTP-запрос, rate limit, secrets и сохранение artifact | runtime capabilities через `AdapterContext` |
| Интерпретация ответа конкретного источника | `sources/<source>` |
| Построение `SourceRecord` и `Claim` | parser/mapper конкретного источника |
| Inline/manifest выбор, сериализация manifest и JCS digest | `runtime` |
| Стабильные transport error codes | `contracts/errors.py`, экспорт через `sdk` |

`AdapterContext.logger` предназначен только для скалярных operational metadata из явного allowlist; остальные context-поля отбрасываются, а structured values закрываются целиком. Адаптер не передаёт в сообщение или structured context raw payload, HTTP headers/body, credentials, URL/URI, полные документы и лишние персональные данные; исходный ответ сохраняется через `save_artifact`.

`CollectRequest` намеренно не содержит `job_id`, `attempt_no`, `investigation_id`, `source`
или envelope metadata. Runtime выбирает adapter по transport-команде и передаёт ему только
`operation`, `purpose`, `query`, limits и deadline. `CollectResult` также не содержит manifest
или digest: adapter возвращает содержательные artifacts/records/claims, а transport packaging
выполняет runtime после успешного завершения adapter.

Каждый source adapter объявляет immutable `AdapterMetadata` с source, version и supported
operations. Runtime строит регистрацию из этой metadata, проверяет operation до вызова адаптера и
не принимает успешный результат с другой adapter version. Ручное дублирование identity при
регистрации запрещено, поэтому completed и failed сообщения используют согласованную provenance.

## Использование контрактов

Общие RabbitMQ- и ingest-контракты находятся в [`contracts/schemas`](../contracts/schemas), а полные примеры - в [`contracts/examples`](../contracts/examples). Они задают переносимую границу между Python workers и Go, но не описывают ответы конкретных источников.

Pydantic-модели workers располагаются в `src/graphx_workers/contracts` и пишутся вручную. Генерация этих моделей из JSON Schema в MVP не используется: условия `oneOf`, `if/then/else`, временные правила и произвольные исходные значения дают менее понятный код, чем небольшие явные модели и validators.

При реализации RabbitMQ runtime контракты применяются так:

1. runtime разбирает входную команду `source.collect.requested.v1` в Pydantic-модель;
2. runtime преобразует payload в узкий SDK `CollectRequest` и выбирает adapter;
3. adapter и mapper возвращают `ArtifactReference`, `SourceRecord` и `Claim`, а не произвольные словари;
4. runtime проверяет `CollectResult`, выбирает inline/manifest, вычисляет JCS digest и строит transport result;
5. Pydantic и JSON Schema проверяют готовое сообщение перед публикацией;
6. контрактные тесты проверяют сериализацию на общих примерах из корневого `contracts`.

Модели конкретного источника, например сырой ответ ICIJ или строка KASE, находятся внутри каталога этого адаптера. Mapper преобразует их в общие ingest-модели. Расширять общую схему полями одного источника нельзя без общей предметной причины.

Классы в `src/graphx_workers/contracts` согласованы с JSON Schema и проверяются на общих примерах. `ContractSchemaRegistry` предоставляет переносимую проверку Draft 2020-12, которую контрактные тесты уже применяют к исходным JSON bytes и готовым сообщениям; RabbitMQ runtime должен вызывать её перед публикацией. `decode_contract_json` до Schema/Pydantic отвергает duplicate keys, trailing data, non-finite numbers и точные целые вне `±(2^53−1)`. Отдельные semantic validators проверяют ссылки, `record_count`, RFC 8785 digest и manifest. Producer вычисляет digest из окончательно подготовленного transport payload, а consumer проверяет его по исходному JSON до нормализации Pydantic-моделью. Schema-файлы не копируются внутрь Python-пакета и остаются единым источником истины в корневом `contracts`.

Доступны три тонких entrypoint с общим runtime. Это режимы развёртывания одного Python-пакета,
а не три независимых набора контрактов. В MVP обязательны только `source.collect.*`; отдельные
`document.parse.*` и `browser.collect.*` не вводятся, пока для них не появятся собственные очередь
или процессная необходимость. В `sources/fixture` находится детерминированный fixture-адаптер;
каталоги `documents` и `normalization` остаются без прикладной реализации до появления первого
использующего их вертикального среза.

Все команды ниже выполняются из корня репозитория.

## ICIJ Offshore Leaks

Из `workers` явно скачайте и подготовьте снимок командой `uv run --locked graphx-icij-refresh`.
`ICIJ_SNAPSHOT_DIRECTORY` задаёт каталог с оригинальным архивом, SQLite-индексом, его SHA-256 и указателем
активного снимка. Для локального запуска по умолчанию используется `.data/icij`. Для контейнеров
смонтируйте каталог со снимками как локальный том и передайте тот же путь всем source workers.
Процессу обновления нужна запись в каталог. Worker использует каталог с правами чтения. Подготовка
сохраняет исходный ZIP перед чтением CSV и ограничивает каждую логическую CSV-запись 256 Ki символов.
Только успешный импорт переключает указатель на проверенный снимок, включая восстановление того же
SHA-256. Worker проверяет SHA-256 индекса перед поиском. При `SOURCE_RATE_LIMITED` команда сообщает
задержку из `Retry-After`, если сервер передал заголовок. Повтор загрузки выполняется оператором.
Чтобы перестроить индекс v5 из уже скачанного ZIP без сети, выполните
`uv run --locked graphx-icij-refresh --reindex`. Команда проверяет SHA-256 и сохраняет исходное
время получения. Пока v5 отсутствует, воркер использует новейший доступный индекс от v2 до v4. Для повторной доставки
незавершённой попытки храните индекс исходной версии для SHA-256 её ZIP.

После применения миграций запустите все source workers с `SOURCE_ICIJ_ENABLED=true`, затем
включите запись источника в каталоге:

```sql
UPDATE sources SET enabled = TRUE, updated_at = NOW() WHERE code = 'icij';
```

Worker выполняет поиск локально. MinIO хранит оригинальный ZIP под ключом попытки до извлечения
совпадений из индекса. Для незавершённых попыток сохраняйте доступность индексов предыдущих
снимков. При отсутствии нужного индекса или активного снимка worker возвращает `SOURCE_UNAVAILABLE`.
Пока запись `icij` включена, флаг `SOURCE_ICIJ_ENABLED` должен быть задан у всех source workers.

Офлайн-проверка описана в [правилах разработки](../docs/15-development.md#fixture-e2e-перед-подключением-icij).
Команда обновления служит ручной проверкой реальной загрузки и импорта у International Consortium of
Investigative Journalists (ICIJ). [Условия использования и ссылки на контрольные записи](../docs/03-sources.md#icij-offshore-leaks).

## Запуск и проверка

### Windows (PowerShell)

```powershell
cd workers
uv sync
uv run graphx-source-worker --check
uv run graphx-document-worker --check
uv run graphx-browser-worker --check

uv run ruff format --check .
uv run ruff check .
uv run mypy
uv run pytest
uv run python tools/integrationtest.py
```

### Linux

```bash
cd workers
uv sync
uv run graphx-source-worker --check
uv run graphx-document-worker --check
uv run graphx-browser-worker --check

uv run ruff format --check .
uv run ruff check .
uv run mypy
uv run pytest
uv run python tools/integrationtest.py
```

Без `--check` source entrypoint требует `RABBITMQ_URL`, объявляет `commands.topic`, `events.topic`, `dead-letter.topic`, `source.collect.q` и отдельную durable очередь `source.commands.dlq`. Постоянно невалидная команда отклоняется без requeue и попадает только в command DLQ; лог содержит безопасные идентификаторы, тип, источник, попытку, стабильный код ошибки и время отклонения, но не содержимое запроса. Временная ошибка обработки или публикации результата приводит к NACK с requeue. Runtime применяет `RABBITMQ_PREFETCH_SOURCE`, ограничивает активные обработчики через `WORKER_CONCURRENCY` и запускает manual-ACK consumer. Он проверяет входные и итоговые bytes по общим JSON Schema, передаёт adapter только SDK context, атомарно сохраняет exact terminal bytes в `TERMINAL_REPLAY_ROOT`, публикует их с publisher confirm и лишь затем подтверждает команду. При shutdown новые доставки останавливаются, выполняющиеся задания получают ограниченное время на завершение, после чего повторно отменяются без ACK, а оставшееся время используется для закрытия transport.

`TERMINAL_REPLAY_ROOT` должен находиться на durable volume, общем для реплик одной consumer group и поддерживающем advisory file locks и atomic hard links. Межпроцессный claim берётся до adapter execution и автоматически освобождается ядром после смерти владельца. После acquisition runtime сверяет inode открытого lock с актуальным pathname, поэтому waiter на удалённом cleanup inode не может работать параллельно с владельцем вновь созданного lock. Journal сохраняется до первой публикации и обеспечивает точное переиздание результата после потери confirm или перезапуска.

`TERMINAL_REPLAY_RETENTION` по умолчанию равен 30 суткам и не может быть меньше суток. Cleanup удаляет только entries за пределами окна со свободным claim; возраст команды сам по себе не запрещает обработку. Настройки `TERMINAL_REPLAY_MAX_ENTRIES`, `TERMINAL_REPLAY_MAX_BYTES` и `TERMINAL_REPLAY_MAX_ENTRY_BYTES` ограничивают journal. Общая нехватка capacity возвращает delivery в очередь и останавливает consumer с ошибкой, чтобы команда не потерялась и не образовала горячий retry loop. Oversized terminal заменяется компактным `CONTRACT_VALIDATION_FAILED` только если в него помещаются реальная версия адаптера и все сохранённые artifacts; частичный список не публикуется, а невозможность сохранить полный failure переводит runtime в capacity-fatal режим. Hot path использует атомарный metadata index, а полный обход каталога выполняется только при cleanup/reconciliation. Journal не заменяет immutable artifact storage: смерть процесса после внешнего запроса, но до terminal result допускает последовательный повтор, поэтому artifact key и проверка hash остаются обязательной частью #11.

Immutable storage использует key `artifacts/v1/{job_id}/{attempt_no}/{encoded-local-ref}` и conditional S3 PUT. Content сначала проходит bounded spool для SHA-256, размера и byte limit, затем передаётся клиенту потоком. Повтор того же key успешен только при совпадении фактических bytes, hash и размера; metadata первого writer остаётся авторитетной, другое содержимое даёт conflict без перезаписи. Участок PUT/reconciliation/регистрации cancellation-safe: daemon-операция владеет spool до прекращения чтения, а первая отмена получает короткое bounded drain-окно для регистрации подтверждённого artifact. Истечение окна или повторная отмена дают uncertain outcome и NACK без terminal result; worker shutdown не ждёт зависший SDK-поток. `source_uri` передаётся как стабильный канонический HTTP(S) URI, включая bracketed IPv6, но без userinfo, query и fragment: resource identifiers из query адаптер обязан перенести в безопасный path-based canonical URI либо не сохранять такой адрес как provenance. HTTP metadata ограничена безопасным allowlist. `original_filename` хранится только как очищенная metadata, а parent задаётся локальной ссылкой. При восстановлении session перечисляет префикс попытки, потоково проверяет фактический SHA-256 каждого объекта и включает найденные references в полный terminal result. Download доступен только для точной ссылки, зарегистрированной текущей session, и выдаёт данные после проверки целостности через bounded spool.

GET/read/close выполняются одним владеющим daemon worker и передают chunks через bounded очередь; cancellation прекращает потребление, но не закрывает body параллельно с `read`. `S3_MAX_INFLIGHT_OPERATIONS` ограничивает все живые SDK operations, включая detached вызовы, и при настроенном storage не может быть ниже `WORKER_CONCURRENCY`. Slot освобождается только после фактического завершения blocking lifecycle; исчерпание лимита и постоянные ошибки конфигурации object store приводят к NACK и остановке consumer, а не к adapter terminal result или hot requeue loop. Подтверждённая infrastructure failure имеет приоритет над одновременной cancellation/deadline.

`sources/fixture` реализует не использующий сеть synthetic adapter для проверки полного SDK/runtime
контракта. Он поддерживает `search_subject` для `person`; идентификатор `fixture_case` выбирает
детерминированный сценарий `success`, `not_found`, `transient` или `permanent`. Сырые ответы
сохраняются через `AdapterContext.save_artifact` до parsing/mapping. Fixture не содержит реальных
персональных данных и не обращается к RabbitMQ, PostgreSQL или object storage напрямую.

Production registry source worker включает fixture-адаптер. Runtime создаёт для попытки
MinIO-backed context, восстанавливает ранее сохранённые objects и сверяет возвращённые адаптером
ссылки с зарегистрированными artifacts. `SOURCE_RESULT_INLINE_MAX_BYTES` задаёт предварительный
порог тела `SourceResult`, после которого runtime дополнительно проверяет полный terminal envelope
в точном replay-формате. Крупный успешный результат потоково сохраняется как JSON manifest под
детерминированным immutable key; `SOURCE_RESULT_MANIFEST_MAX_BYTES` ограничивает его 16 MiB и не
может быть ниже inline threshold. Отдельный terminal payload limit применяется до JCS digest и
защищает также inline `not_found` и warnings manifest-результата. Scalar/node limits применяются к окончательному содержимому вместе
с recovered artifacts до reconciliation и повторно после него, а source-only concurrency-aware
serialization budget ограничивает временную память процесса. Source-конфигурация обязана разрешать `application/json`
для runtime manifest. RabbitMQ получает только manifest reference, исходные artifact references и версии обработки.
`not_found` всегда остаётся inline. Transport runtime не получает доступ к
PostgreSQL; регистрация результата принадлежит Go consumer. Document и browser entrypoints пока
остаются явными scaffold-процессами.

Production image собирается из корня репозитория, чтобы сохранить единый источник JSON Schema:

```bash
docker build -f workers/Dockerfile .
```

Production image устанавливает runtime и все транзитивные зависимости через `uv sync --locked --no-dev` из committed `uv.lock`. `tools/integrationtest.py` поднимает изолированные RabbitMQ и MinIO, собирает этот image, проводит через контейнер реальный command→manifest-result flow, проверяет stored original, manifest schema/semantics и exact duplicate replay, а затем проверяет confirm/ACK, broker NACK, физический разрыв AMQP-соединения до confirm, concurrency, graceful shutdown, immutable streaming upload/download, concurrent retry, conflict, recovery и обязательное versioning. После проверки контейнеры, сеть и volume удаляются. Обычный `pytest` пропускает infrastructure-тесты без `RABBITMQ_TEST_URL` и `MINIO_TEST_URL`.

См. [контракт адаптера](../docs/10-source-adapters.md) и [сообщения RabbitMQ](../docs/09-messaging.md).
## Публичные документы KASE

Локальный сценарий поддерживает эмитента KZAP. В форме выберите «Организация», включите
режим «Реальные источники» и введите `KZAP`, `Казатомпром` или `Kazatomprom`.
Поиск по названию учитывает регистр, кавычки, пробелы, формы АО/JSC и известные
части полного названия. Поддерживаются характерные префиксы вроде `Казатом` и
опечатки вроде `Казатомпорм`. Для длинного названия допускаются до двух редакций,
включая перестановку соседних букв. Слова, относящиеся к другой организации,
остаются частью запроса. Для явно заданного идентификатора `ticker` требуется
точное совпадение `KZAP`. Первичный поиск возвращает организацию из раскрытия,
а `claim.qualifiers.kase_issuer_search` хранит способ и версию поиска.
После подтверждения результата KASE планировщик ставит отдельную задачу enrichment
с исходным запросом discovery.

1. Поместите [раскрытие от 8 апреля 2024 года](https://kase.kz/files/emitters/KZAP/kzap_relizs_080424_36.pdf)
   под именем `kzap_relizs_080424_36.pdf` и [годовой отчёт за 2021 год](https://kase.kz/files/emitters/KZAP/kzapp_2021_eng.pdf)
   под именем `kzapp_2021_eng.pdf` в `.data/kase` в корне репозитория.
   Для запуска worker вне Compose укажите абсолютный `KASE_DOCUMENT_DIRECTORY`.
2. Установите `SOURCE_KASE_ENABLED=true` и выполните `docker compose up -d --build` в корне репозитория.
   Compose монтирует каталог только для чтения. После миграций включите запись в
   локальной БД командой `docker compose exec postgres psql -U graphx -d graphx -c "UPDATE sources SET enabled = true WHERE code = 'kase'"`.
3. Сохраните решение по найденной организации. В результате enrichment появятся claims
   о прекращении полномочий, ожидаемом назначении и роли председателя на дату снимка.
   Доказательство содержит оригинал PDF, физический номер страницы и фрагмент с
   нормализованными пробелами. Получение артефакта датируется при его приёме worker.

Раскрытие даёт дату публикации по [карточке KASE](https://kase.kz/en/information/news/show/1518706/)
и отдельную дату прекращения полномочий в `qualifiers.event_date`. Подтверждённое назначение
поддерживается в том же формате раскрытия. Прогноз хранится как атрибут с `status=expected`.
Снимок в разделе 4.5.2 отчёта хранит дату в `snapshot_at` с якорем 00:00 UTC.
У событий, прогноза и снимка границы интервала остаются неизвестными.

Адаптер читает только два подготовленных PDF с текстовым слоем. Каждый документ ограничен
16 МиБ и настройкой `ARTIFACT_MAX_BYTES`. Извлечение страницы выполняется в отдельном
процессе в пределах дедлайна job. Парсер ограничивает декодирование и обход структуры PDF.
В Linux процессу выделяется до 256 МиБ адресного пространства. Если файл отсутствует,
worker сообщает `SOURCE_UNAVAILABLE`.
Подписной [KASE Corporate Events](https://kase.kz/en/information/corporate-events) требует
договора с биржей. Публичная [спецификация IRIS API](https://kase.kz/uploads/iris_api_v2_24_00_eng_dc5af7c4f4.pdf)
описывает доступ через очереди и учётную запись. Доступный метод и условия получения
сведений о составе правления для GraphX не подтверждены.
