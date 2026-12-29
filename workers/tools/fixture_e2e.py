"""Run the first GraphX vertical slice against isolated local services."""

import argparse
import asyncio
import hashlib
import io
import json
import os
import shutil
import socket
import subprocess
import sys
from collections.abc import Callable
from contextlib import ExitStack
from copy import copy
from csv import DictReader
from dataclasses import replace
from datetime import UTC, datetime
from pathlib import Path
from tempfile import TemporaryDirectory
from time import monotonic, sleep
from typing import Any
from urllib.error import HTTPError, URLError
from urllib.request import ProxyHandler, Request, build_opener
from uuid import UUID, uuid4
from zipfile import ZipFile, ZipInfo

import aio_pika
import boto3  # type: ignore[import-untyped]
from aio_pika.abc import (
    AbstractConnection,
    AbstractExchange,
    AbstractIncomingMessage,
    AbstractQueue,
)
from botocore.config import Config  # type: ignore[import-untyped]
from kase_fixture import write_kase_fixture

from graphx_workers.config import WorkerKind, WorkerSettings
from graphx_workers.runtime.application import run_source_worker
from graphx_workers.runtime.logging import configure_logging
from graphx_workers.runtime.processor import AdapterRegistration
from graphx_workers.runtime.rabbitmq import (
    COMMANDS_EXCHANGE,
    EVENTS_EXCHANGE,
    REQUESTED_ROUTING_KEY,
)
from graphx_workers.runtime.terminal import COMPLETED_ROUTING_KEY, FAILED_ROUTING_KEY
from graphx_workers.sdk import AdapterContext, CollectRequest, CollectResult
from graphx_workers.sources.fixture import FixtureAdapter
from graphx_workers.sources.fixture.client import FixtureCase, FixtureClient, FixtureResponse
from graphx_workers.sources.icij.snapshot import ARCHIVE_URL, CSV_NAME, SnapshotStore
from graphx_workers.sources.kase.adapter import ANNUAL, NOTICE

ROOT = Path(__file__).resolve().parents[2]
API = ROOT / "apps/api"
WEB = ROOT / "apps/web"
BUCKET = "graphx-fixture-e2e"
FAILED_SOURCE = "fixture-e2e-failure"
ORIGINAL = b'{"case":"success","person":{"external_id":"fixture-person-1","name":"Ada Fixture"}}'
NO_MATCH = b'{"case":"not_found","person":null}'
INVALID_RESPONSE = b'{"case":"permanent","person":'
HTTP = build_opener(ProxyHandler({}))


class FailingFixture(FixtureClient):
    def fetch(self, fixture_case: FixtureCase) -> FixtureResponse:
        return super().fetch("permanent")


class FailingFixtureAdapter(FixtureAdapter):
    metadata = replace(FixtureAdapter.metadata, source=FAILED_SOURCE)


class AlternateNameFixture(FixtureClient):
    def fetch(self, fixture_case: FixtureCase) -> FixtureResponse:
        response = super().fetch(fixture_case)
        if fixture_case == "success":
            return replace(
                response,
                content=ORIGINAL.replace(b"Ada Fixture", b"Ada Fixtures").replace(
                    b"fixture-person-1", b"fixture-person-2"
                ),
                source_uri="https://example.test/fixture/person/2",
                etag="fixture-response-alternate-v1",
            )
        return response


class ReviewFixtureAdapter(FixtureAdapter):
    async def collect(self, request: CollectRequest, context: AdapterContext) -> CollectResult:
        if request.purpose == "enrichment":
            await asyncio.sleep(6)
            query = request.query.model_copy(update={"identifiers": {"fixture_case": "not_found"}})
            return await super().collect(request.model_copy(update={"query": query}), context)
        if request.query.name == "Ada Fixtures":
            return await FixtureAdapter(AlternateNameFixture()).collect(request, context)
        return await super().collect(request, context)


async def worker() -> None:
    settings = WorkerSettings(worker_kind=WorkerKind.SOURCE)
    await run_source_worker(
        settings,
        configure_logging(settings.log_level, settings.log_format),
        registrations=(
            AdapterRegistration(adapter=ReviewFixtureAdapter()),
            AdapterRegistration(adapter=FailingFixtureAdapter(FailingFixture())),
        ),
    )


def run(
    command: list[str],
    *,
    cwd: Path | None = None,
    env: dict[str, str] | None = None,
    input: str | None = None,
) -> str:
    result = subprocess.run(
        command,
        check=True,
        timeout=180,
        stdout=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        cwd=cwd,
        env=env,
        input=input,
    )
    return result.stdout.strip()


def json_object(data: str | bytes) -> dict[str, Any]:
    result = json.loads(data)
    assert isinstance(result, dict)
    return result


def wait_for[T](description: str, predicate: Callable[[], T | None]) -> T:
    deadline = monotonic() + 35
    while monotonic() < deadline:
        value = predicate()
        if value is not None:
            return value
        sleep(0.1)
    raise TimeoutError(f"Timed out waiting for {description}")


def free_address() -> str:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return f"127.0.0.1:{sock.getsockname()[1]}"


def ready(url: str) -> bool | None:
    try:
        with HTTP.open(url, timeout=2) as response:
            return response.status == 200 or None
    except URLError:
        return None


class Stack:
    def __init__(self, directory: Path, cleanup: ExitStack) -> None:
        self.directory = directory
        self.cleanup = cleanup
        self.compose = [
            "docker",
            "compose",
            "--env-file",
            str(directory / "compose.env"),
            "-p",
            f"graphx-e2e-{uuid4().hex[:12]}",
            "-f",
            str(ROOT / "testdata/e2e/compose.yaml"),
        ]
        (directory / "compose.env").touch()
        # Keep OS/toolchain settings while excluding GraphX overrides and proxies from the shell.
        self.env = {
            name: os.environ[name]
            for name in (
                "Path",
                "PATH",
                "PATHEXT",
                "SYSTEMROOT",
                "WINDIR",
                "COMSPEC",
                "TEMP",
                "TMP",
                "TMPDIR",
                "HOME",
                "USERPROFILE",
                "LOCALAPPDATA",
                "APPDATA",
                "GOPATH",
                "GOBIN",
                "GOCACHE",
                "GOMODCACHE",
                "LD_LIBRARY_PATH",
                "DISPLAY",
                "XDG_RUNTIME_DIR",
            )
            if name in os.environ
        }
        self.env.update(
            APP_ENV="test",
            LOG_LEVEL="info",
            LOG_FORMAT="json",
            GOPROXY="off",
            GONOPROXY="none",
            GOSUMDB="off",
            GOTOOLCHAIN="local",
            GOFLAGS="-mod=readonly",
            API_HTTP_ADDR=free_address(),
            CONTRACT_SCHEMA_ROOT=str(ROOT / "contracts/schemas"),
            TERMINAL_REPLAY_ROOT=str(directory / "replay"),
            SOURCE_RESULT_INLINE_MAX_BYTES="1",
            S3_BUCKET_ARTIFACTS=BUCKET,
            S3_REGION="local",
            S3_ACCESS_KEY="test_access",
            S3_SECRET_KEY="test_secret_password",
            S3_USE_PATH_STYLE="true",
            S3_REQUIRE_VERSIONING="true",
            VITE_API_BASE_URL="/api/v1",
        )
        self.api = f"http://{self.env['API_HTTP_ADDR']}"
        self.processes: dict[str, subprocess.Popen[bytes]] = {}

    def start(self) -> None:
        run(["node", "scripts/fixture-e2e.mjs", str(self.directory / "web")], cwd=WEB, env=self.env)
        run(
            [
                "go",
                "build",
                "-o",
                str(self.directory),
                "./cmd/api",
                "./cmd/publisher",
                "./cmd/consumer",
            ],
            cwd=API,
            env=self.env,
        )
        self.cleanup.callback(run, [*self.compose, "down", "-v", "--remove-orphans"])
        run([*self.compose, "up", "-d", "--wait", "--wait-timeout", "90", "--pull", "never"])
        pg = run([*self.compose, "port", "postgres", "5432"])
        rabbit = run([*self.compose, "port", "rabbitmq", "5672"])
        minio = run([*self.compose, "port", "minio", "9000"])
        self.env.update(
            POSTGRES_DSN=f"postgres://test_user:test_password@{pg}/graphx_test?sslmode=disable",
            RABBITMQ_URL=f"amqp://test_user:test_password@{rabbit}/graphx_test",
            S3_ENDPOINT=f"http://{minio}",
        )
        goose_bin = run(["go", "env", "GOBIN"], env=self.env)
        if not goose_bin:
            goose_bin = str(Path(run(["go", "env", "GOPATH"], env=self.env)) / "bin")
        goose = shutil.which("goose") or str(Path(goose_bin) / self.binary_name("goose"))
        run(
            [
                goose,
                "-dir",
                str(ROOT / "db/migrations"),
                "postgres",
                self.env["POSTGRES_DSN"],
                "up",
            ],
            env=self.env,
        )
        wait_for("MinIO", lambda: ready(f"http://{minio}/minio/health/ready"))
        self.s3 = boto3.client(
            "s3",
            endpoint_url=self.env["S3_ENDPOINT"],
            region_name=self.env["S3_REGION"],
            aws_access_key_id=self.env["S3_ACCESS_KEY"],
            aws_secret_access_key=self.env["S3_SECRET_KEY"],
            config=Config(
                s3={"addressing_style": "path"}, connect_timeout=2, read_timeout=3, proxies={}
            ),
        )
        self.s3.create_bucket(Bucket=BUCKET)
        self.s3.put_bucket_versioning(Bucket=BUCKET, VersioningConfiguration={"Status": "Enabled"})
        self.start_process("api")
        wait_for("Go API readiness", lambda: ready(self.api + "/health/ready"))

    @staticmethod
    def binary_name(name: str) -> str:
        return name + ".exe" if os.name == "nt" else name

    def start_process(self, name: str, *, production_worker: bool = False) -> None:
        command = [str(self.directory / self.binary_name(name))]
        if name == "worker":
            command = (
                [sys.executable, "-m", "graphx_workers.entrypoints.source_worker"]
                if production_worker
                else [sys.executable, str(Path(__file__).resolve()), "--worker"]
            )
        if name == "publisher":
            self.env["PUBLISHER_METRICS_ADDR"] = free_address()
        with (self.directory / f"{name}.log").open("ab") as log:
            process = subprocess.Popen(
                command,
                cwd=API,
                env=self.env,
                stdout=log,
                stderr=subprocess.STDOUT,
            )
        self.processes[name] = process
        self.cleanup.callback(self.stop_process, process)

    @staticmethod
    def stop_process(process: subprocess.Popen[bytes]) -> None:
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=5)

    def log_events(self, process: str, message: str, **fields: Any) -> list[dict[str, Any]]:
        path = self.directory / f"{process}.log"
        events = []
        for line in path.read_text(encoding="utf-8", errors="replace").splitlines():
            try:
                event = json_object(line)
            except json.JSONDecodeError:
                continue
            if event.get("msg", event.get("message")) == message and all(
                event.get(key) == value for key, value in fields.items()
            ):
                events.append(event)
        if self.processes[process].poll() is not None:
            raise RuntimeError(f"{process} stopped unexpectedly")
        return events

    def committed(self, result: dict[str, Any], *, deliveries: int = 1, **fields: Any) -> None:
        def acked() -> bool | None:
            events = self.log_events(
                "consumer",
                "source result committed",
                message_id=result["message_id"],
                **fields,
            )
            return len(events) >= deliveries or None

        wait_for(
            "Go consumer ACK",
            acked,
        )

    def sql(self, query: str) -> str:
        return run(
            [
                *self.compose,
                "exec",
                "-T",
                "postgres",
                "psql",
                "-XAt",
                "-v",
                "ON_ERROR_STOP=1",
                "-U",
                "test_user",
                "-d",
                "graphx_test",
            ],
            input=query,
        )

    def http(
        self,
        path: str,
        *,
        data: dict[str, Any] | None = None,
        expected_status: int = 200,
        method: str | None = None,
    ) -> tuple[Any, bytes]:
        headers = {}
        body = None
        if data is not None:
            body = json.dumps(data).encode()
            headers = {"Content-Type": "application/json", "Idempotency-Key": str(uuid4())}
        assert path.startswith("/api/v1/"), path
        try:
            with HTTP.open(
                Request(self.api + path, body, headers, method=method), timeout=15
            ) as response:
                assert response.status == expected_status, response.status
                return response.headers, response.read()
        except HTTPError as error:
            if error.code != expected_status:
                raise
            with error:
                return error.headers, error.read()

    def create(
        self, sources: list[str], case: str = "success", *, name: str = "Ada Fixture"
    ) -> str:
        _, body = self.http(
            "/api/v1/investigations",
            data={
                "subject": {
                    "type": "person",
                    "name": name,
                    "identifiers": {"fixture_case": case},
                },
                "limits": {"sources": sources},
            },
            expected_status=202,
        )
        return str(UUID(json.loads(body)["id"]))

    def status(self, investigation: str) -> dict[str, Any]:
        _, body = self.http(f"/api/v1/investigations/{investigation}/status")
        return json_object(body)

    def review(self, investigation: str) -> dict[str, Any]:
        _, body = self.http(f"/api/v1/investigations/{investigation}/reviews")
        (summary,) = json_object(body)["items"]
        _, detail = self.http(f"/api/v1/reviews/{UUID(summary['id'])}")
        return json_object(detail)

    def seed_candidate(self, investigation: str) -> str:
        review = self.review(investigation)
        _, response = self.http(
            f"/api/v1/reviews/{UUID(review['id'])}/decision",
            data={
                "decision": "none_of_above",
                "candidate_id": None,
                "expected_version": review["lock_version"],
                "reason": None,
            },
        )
        decision = json_object(response)
        assert decision["enrichment_scheduled"] is True
        return str(UUID(decision["resolved_entity_id"]))

    def browser(self, browser: str, scenario: str, investigation: str | None = None) -> str:
        command = [
            "node",
            "scripts/fixture-e2e.mjs",
            str(self.directory / "web"),
            browser,
            self.api,
            scenario,
        ]
        if investigation:
            command.append(investigation)
        output = run(command, cwd=WEB, env=self.env)
        prefix = "GRAPHX_INVESTIGATION_ID="
        for line in output.splitlines():
            if line.startswith(prefix):
                return str(UUID(line.removeprefix(prefix)))
        raise RuntimeError(f"No investigation ID returned by the browser script: {output}")

    def counts(self, job: str) -> dict[str, Any]:
        return json_object(
            self.sql(f"""
            with receipts as (
                select * from source_job_results where source_job_id = '{job}'
            ), runs as (
                select * from processing_runs
                where source_job_result_id in (select id from receipts)
            ), records as (
                select id from source_records where processing_run_id in (select id from runs)
            )
            select json_build_object(
                'receipts', (select count(*) from receipts),
                'inbox', (select count(*) from consumed_messages
                          where source_job_result_id in (select id from receipts)),
                'artifacts', (select count(*) from source_job_result_artifacts
                              where source_job_result_id in (select id from receipts)),
                'runs', (select count(*) from runs),
                'records', (select count(*) from records),
                'claims', (select count(*) from claims
                           where subject_source_record_id in (select id from records)),
                'outbox', (select count(*) from outbox_messages
                           where aggregate_id = '{job}' and published_at is not null)
            );
        """)
        )

    def verify_evidence(self, job: str) -> None:
        # The status DTO exposes counts. Read the IDs from the isolated database to address #62.
        ids = json.loads(
            self.sql(f"""
            select json_build_array(claim.id, record.id, run.id, run.artifact_id)
            from source_job_results result
            join processing_runs run on run.source_job_result_id = result.id
            join source_records record on record.processing_run_id = run.id
            join claims claim on claim.subject_source_record_id = record.id
            where result.source_job_id = '{job}';
        """)
        )
        claim_id, record_id, run_id, artifact_id = ids
        _, body = self.http(f"/api/v1/claims/{claim_id}/evidence")
        evidence = json.loads(body)
        claim, record = evidence["claim"], evidence["source_record"]
        processing, artifact = evidence["processing"], evidence["artifact"]
        assert claim["id"] == claim_id and claim["subject_source_record_id"] == record_id
        assert claim["predicate"] == "name"
        assert claim["raw_value"] == "Ada Fixture" and claim["normalized_value"] == "ada fixture"
        assert record == {
            "id": record_id,
            "source_code": "fixture",
            "record_type": "person",
            "external_id": "fixture-person-1",
        }
        assert processing == {
            "id": run_id,
            "schema_version": "fixture-person/1",
            "adapter_version": "fixture-adapter/1.0.0",
            "parser_version": "fixture-parser/1.0.0",
            "mapping_version": "fixture-mapper/1.0.0",
            "normalization_version": "graphx-normalization/1.0.0",
        }
        assert artifact["id"] == artifact_id and artifact["kind"] == "raw_response"
        assert evidence["evidence_locator"] == {"json_pointer": "/person/name"}
        assert evidence["evidence_excerpt"] == "Ada Fixture"
        self.download(artifact["content_url"], ORIGINAL, artifact)

    def download(
        self,
        path: str,
        original: bytes,
        artifact: dict[str, Any],
        media_type: str = "application/json",
    ) -> None:
        headers, body = self.http(path)
        digest = hashlib.sha256(original).hexdigest()
        assert body == original
        assert artifact["sha256"] == digest and artifact["byte_size"] == len(original)
        assert headers["ETag"] == f'"{digest}"'
        assert headers["Content-Disposition"] == "attachment"
        assert headers.get_content_type() == media_type

    def verify_raw_result(
        self,
        job: str,
        result: dict[str, Any],
        original: bytes,
        media_type: str = "application/json",
    ) -> None:
        (artifact,) = result["payload"]["artifacts"]
        assert artifact["kind"] == "raw_response"
        artifact_id = self.sql(f"""
            select link.artifact_id from source_job_result_artifacts link
            join source_job_results result on result.id = link.source_job_result_id
            where result.source_job_id = '{job}' and link.role = 'raw_response';
        """)
        self.download(
            f"/api/v1/artifacts/{UUID(artifact_id)}/content", original, artifact, media_type
        )


async def receive(queue: AbstractQueue) -> tuple[AbstractIncomingMessage, dict[str, Any]]:
    async with asyncio.timeout(35):
        while (delivery := await queue.get(fail=False, timeout=5)) is None:
            await asyncio.sleep(0.1)
        await delivery.ack()
        message = json_object(delivery.body)
        assert delivery.delivery_mode == aio_pika.DeliveryMode.PERSISTENT
        assert delivery.content_type == "application/json"
        assert delivery.message_id == message["message_id"]
        assert delivery.type == delivery.routing_key == message["type"]
        if delivery.type in (COMPLETED_ROUTING_KEY, FAILED_ROUTING_KEY):
            assert delivery.correlation_id == message["correlation_id"]
        return delivery, message


async def publish(exchange: AbstractExchange, delivery: AbstractIncomingMessage) -> None:
    assert delivery.routing_key is not None
    await exchange.publish(
        copy(delivery),
        routing_key=delivery.routing_key,
        mandatory=True,
    )


def check_lineage(command: dict[str, Any], result: dict[str, Any], investigation: str) -> str:
    assert command["correlation_id"] == result["correlation_id"] == investigation
    assert command["payload"]["investigation_id"] == investigation
    assert result["causation_id"] == command["message_id"]
    assert result["root_command_id"] == command["root_command_id"]
    assert result["payload"]["job_id"] == command["payload"]["job_id"]
    assert result["payload"]["attempt_no"] == command["payload"]["attempt_no"] == 1
    return str(UUID(command["payload"]["job_id"]))


async def check_slice(
    stack: Stack,
    browser: str,
    *,
    include_icij: bool,
    kase_documents: Path | None = None,
    synthetic_kase: bool = False,
) -> None:
    async with await aio_pika.connect(stack.env["RABBITMQ_URL"], timeout=10) as connection:
        channel = await connection.channel(publisher_confirms=True, on_return_raises=True)
        commands = await channel.declare_exchange(COMMANDS_EXCHANGE, "topic", durable=True)
        events = await channel.declare_exchange(EVENTS_EXCHANGE, "topic", durable=True)
        command_tap = await channel.declare_queue(exclusive=True)
        result_tap = await channel.declare_queue(exclusive=True)
        await command_tap.bind(commands, REQUESTED_ROUTING_KEY)
        for routing_key in (COMPLETED_ROUTING_KEY, FAILED_ROUTING_KEY):
            await result_tap.bind(events, routing_key)

        stack.start_process("consumer")
        await wait_for_broker_consumer(connection, "core.events.q")
        if kase_documents is not None:
            assert stack.sql("select mode, enabled from sources where code = 'kase';") == "file|f"
            stack.sql("update sources set enabled = true where code = 'kase';")
            stack.env.update(
                SOURCE_KASE_ENABLED="true", KASE_DOCUMENT_DIRECTORY=str(kase_documents)
            )
            if not synthetic_kase:
                stack.env["SOURCE_RESULT_INLINE_MAX_BYTES"] = "65536"
        stack.start_process("worker", production_worker=kase_documents is not None)
        await wait_for_broker_consumer(connection, "source.collect.q")
        stack.start_process("publisher")
        wait_for(
            "Go publisher readiness",
            lambda: (
                stack.log_events(
                    "publisher",
                    "outbox publisher started",
                )
                or None
            ),
        )

        if kase_documents is not None:
            await check_kase(
                stack, browser, command_tap, result_tap, kase_documents, synthetic_kase
            )
            return

        print("success: browser → outbox → worker → ingestion → evidence", flush=True)
        investigation = await asyncio.to_thread(stack.browser, browser, "success")
        primary_seed = investigation
        delivery, command = await receive(command_tap)
        original_delivery, result = await receive(result_tap)
        job = check_lineage(command, result, investigation)
        assert result["type"] == COMPLETED_ROUTING_KEY
        assert result["payload"]["outcome"] == "succeeded"
        assert result["payload"]["manifest"] and not result["payload"]["records"]
        stack.committed(result, applied=True, duplicate=False)
        counts = {
            "receipts": 1,
            "inbox": 1,
            "artifacts": 2,
            "runs": 1,
            "records": 1,
            "claims": 1,
            "outbox": 1,
        }
        assert stack.counts(job) == counts
        stack.verify_evidence(job)

        print("duplicate command and result", flush=True)
        versions = stack.s3.list_object_versions(Bucket=BUCKET)["Versions"]
        assert len(versions) == 2
        await publish(commands, delivery)
        replayed_command, _ = await receive(command_tap)
        replayed_result, _ = await receive(result_tap)
        assert replayed_command.body == delivery.body
        assert replayed_result.body == original_delivery.body
        stack.committed(result, duplicate=True)
        # Independently redeliver the original result after the command replay was consumed.
        await publish(events, original_delivery)
        await receive(result_tap)
        stack.committed(result, duplicate=True, deliveries=2)
        assert stack.counts(job) == counts
        assert stack.s3.list_object_versions(Bucket=BUCKET)["Versions"] == versions
        stack.verify_evidence(job)

        print("not_found", flush=True)
        investigation = stack.create(["fixture"], "not_found")
        _, command = await receive(command_tap)
        _, result = await receive(result_tap)
        job = check_lineage(command, result, investigation)
        assert result["payload"]["outcome"] == "not_found"
        stack.committed(result, applied=True, status="not_found")
        observed = stack.counts(job)
        assert observed["records"] == observed["claims"] == 0
        assert observed["receipts"] == observed["inbox"] == observed["artifacts"] == 1
        stack.verify_raw_result(job, result, NO_MATCH)
        await asyncio.to_thread(stack.browser, browser, "not_found", investigation)

        print("partial source failure", flush=True)
        stack.sql(f"""
            insert into sources (id, code, name, mode, enabled, launch_order)
            values ('{uuid4()}', '{FAILED_SOURCE}', 'E2E failing fixture', 'file', true, 1);
        """)
        investigation = stack.create(["fixture", FAILED_SOURCE])
        by_command = {}
        for _ in range(2):
            _, command = await receive(command_tap)
            by_command[command["message_id"]] = command
        for _ in range(2):
            _, result = await receive(result_tap)
            command = by_command.pop(result["causation_id"])
            job = check_lineage(command, result, investigation)
            if command["payload"]["source"] == FAILED_SOURCE:
                assert result["type"] == FAILED_ROUTING_KEY
                assert result["payload"]["error"]["code"] == "SOURCE_INVALID_RESPONSE"
                stack.committed(result, applied=True, status="failed")
                assert stack.counts(job) == {
                    "receipts": 1,
                    "inbox": 1,
                    "artifacts": 1,
                    "runs": 0,
                    "records": 0,
                    "claims": 0,
                    "outbox": 1,
                }
                stack.verify_raw_result(job, result, INVALID_RESPONSE)
            else:
                assert command["payload"]["source"] == "fixture"
                stack.committed(result, applied=True, status="succeeded")
                stack.verify_evidence(job)
        status = stack.status(investigation)
        assert status["status"] in {"running", "completed_partial"}
        assert status["partial_result"] == {"succeeded_jobs": 1, "sources_with_results": 1}
        assert status["progress"]["active_jobs"] == 0
        assert status["progress"]["terminal_jobs"] == status["progress"]["known_jobs"] == 2
        await asyncio.to_thread(stack.browser, browser, "partial", investigation)
        stack.sql(f"update sources set enabled = false where code = '{FAILED_SOURCE}';")

        print("late result after cancellation", flush=True)
        stack.stop_process(stack.processes["consumer"])
        investigation = stack.create(["fixture"])
        _, command = await receive(command_tap)
        _, result = await receive(result_tap)
        job = check_lineage(command, result, investigation)
        assert result["payload"]["outcome"] == "succeeded"
        assert stack.counts(job)["receipts"] == 0
        # POST /cancel is a stub. Set the existing cancellation state before delivering to Go.
        stack.sql(f"""
            begin;
            update source_jobs set status = 'cancelled', finished_at = now() where id = '{job}';
            update investigations set status = 'cancelled', completed_at = now()
            where id = '{investigation}';
            commit;
        """)
        stack.start_process("consumer")
        stack.committed(
            result, applied=False, duplicate=False, ignored_reason="late_cancelled_investigation"
        )
        assert (
            stack.sql(f"""
            select applied, ignored_reason from source_job_results where source_job_id = '{job}';
        """)
            == "f|late_cancelled_investigation"
        )
        assert stack.counts(job) == {
            "receipts": 1,
            "inbox": 1,
            "artifacts": 2,
            "runs": 0,
            "records": 0,
            "claims": 0,
            "outbox": 1,
        }
        stack.verify_raw_result(job, result, ORIGINAL)
        await asyncio.to_thread(stack.browser, browser, "cancelled", investigation)

        print("entity details: both review decisions and original availability", flush=True)

        async def fixture_result(investigation: str, purpose: str) -> None:
            _, command = await receive(command_tap)
            _, result = await receive(result_tap)
            check_lineage(command, result, investigation)
            assert command["payload"]["purpose"] == purpose
            expected = "not_found" if purpose == "enrichment" else "succeeded"
            assert result["payload"]["outcome"] == expected
            stack.committed(result, applied=True, duplicate=False)

        primary = stack.seed_candidate(primary_seed)
        await fixture_result(primary_seed, "enrichment")
        secondary_seed = stack.create(["fixture"], name="Ada Fixtures")
        await fixture_result(secondary_seed, "subject_discovery")
        secondary = stack.seed_candidate(secondary_seed)
        await fixture_result(secondary_seed, "enrichment")
        for scenario in ("select-candidate", "none-of-above"):
            investigation = await asyncio.to_thread(stack.browser, browser, scenario)
            await fixture_result(investigation, "subject_discovery")
            await fixture_result(investigation, "enrichment")
            review = stack.review(investigation)
            candidates = review["candidates"]
            assert [candidate["entity"]["id"] for candidate in candidates] == [primary, secondary]
            assert candidates[0]["score"] > candidates[1]["score"]
            entity_id = str(UUID(review["decision"]["entity_id"]))
            if scenario == "select-candidate":
                assert review["decision"]["decision"] == "select_candidate"
                assert entity_id == primary
            else:
                assert review["decision"]["decision"] == "none_of_above"
                assert entity_id not in {primary, secondary}
                (name,) = review["source_record"]["attributes"]
                _, body = stack.http(f"/api/v1/claims/{UUID(name['claim_id'])}/evidence")
                artifact_id = UUID(json_object(body)["artifact"]["id"])
                key = stack.sql(f"select object_key from artifacts where id = '{artifact_id}'")
                assert key
                stack.s3.put_object(
                    Bucket=BUCKET,
                    Key=key,
                    Body=b"!" * len(ORIGINAL),
                    ContentType="application/json",
                )
                await asyncio.to_thread(stack.browser, browser, "corrupt-original", investigation)

        if include_icij:
            stack.stop_process(stack.processes["worker"])
            store = SnapshotStore(stack.directory / "icij")
            archive = io.BytesIO()
            fixture = ROOT / "workers/tests/fixtures/icij" / CSV_NAME
            names = (
                "99000003,İpek Graphx-fixture,,,Synthetic Fixture,,\n"
                "99000004,Ipek Graphx-fixture,,,Synthetic Fixture,,\n"
                "99000005,Ada Fixture,,,Synthetic Fixture,,Synthetic biography documents a person\n"
                "99000006,Ada Fixture,,,Synthetic Fixture,,Synthetic register documents a company\n"
            ).encode()
            with ZipFile(archive, "w") as zipped:
                zipped.writestr(ZipInfo(CSV_NAME), fixture.read_bytes().rstrip() + b"\n" + names)
            original_zip = archive.getvalue()
            snapshot = store.install([original_zip], datetime(2026, 11, 30, 12, tzinfo=UTC))
            stack.env.update(
                SOURCE_ICIJ_ENABLED="true", ICIJ_SNAPSHOT_DIRECTORY=str(store.directory)
            )
            assert stack.sql("select mode, enabled from sources where code = 'icij';") == "bulk|f"
            stack.sql("update sources set enabled = true where code = 'icij';")
            stack.start_process("worker", production_worker=True)
            await wait_for_broker_consumer(connection, "source.collect.q")
            await check_icij(stack, browser, command_tap, result_tap, events, original_zip)
            await check_icij_failure(
                stack,
                store,
                snapshot.checksum,
                command_tap,
                result_tap,
                events,
                await channel.get_queue("core.events.dlq", ensure=True),
            )


async def check_kase(
    stack: Stack,
    browser: str,
    commands: AbstractQueue,
    results: AbstractQueue,
    directory: Path,
    synthetic: bool,
) -> None:
    print("KASE: organization form, discovery, decision, enrichment and PDF evidence", flush=True)
    with_error = {
        "subject": {"type": "person", "name": "KZAP"},
        "limits": {"sources": ["kase"]},
    }
    try:
        stack.http("/api/v1/investigations", data=with_error, expected_status=202)
    except HTTPError as error:
        with error:
            assert error.code == 400
            assert json_object(error.read())["code"] == "SOURCE_NOT_AVAILABLE"
    else:
        raise AssertionError("KASE accepted a person investigation")
    investigation = await asyncio.to_thread(stack.browser, browser, "kase")
    _, discovery = await receive(commands)
    _, result = await receive(results)
    discovery_job = check_lineage(discovery, result, investigation)
    assert discovery["payload"]["purpose"] == "subject_discovery"
    assert discovery["payload"]["source"] == "kase"
    assert discovery["payload"]["query"]["type"] == "organization"
    assert result["type"] == COMPLETED_ROUTING_KEY, result["payload"].get("error", {}).get("code")
    assert result["payload"]["outcome"] == "succeeded"
    assert bool(result["payload"]["manifest"]) == synthetic
    stack.committed(result, applied=True, status="succeeded")
    assert stack.counts(discovery_job)["records"] == 1
    review = await asyncio.to_thread(stack.review, investigation)
    entity_id = await asyncio.to_thread(stack.seed_candidate, investigation)
    _, enrichment = await receive(commands)
    _, result = await receive(results)
    job = check_lineage(enrichment, result, investigation)
    assert enrichment["payload"]["purpose"] == "enrichment"
    assert enrichment["payload"]["source"] == "kase"
    assert enrichment["payload"]["query"] == discovery["payload"]["query"]
    assert enrichment["causation_id"] == enrichment["root_command_id"]
    assert result["type"] == COMPLETED_ROUTING_KEY, result["payload"].get("error", {}).get("code")
    assert result["payload"]["outcome"] == "succeeded"
    assert bool(result["payload"]["manifest"]) == synthetic
    stack.committed(result, applied=True, status="succeeded")
    _, resolution = stack.http(f"/api/v1/reviews/{UUID(review['id'])}")
    assert json_object(resolution)["decision"]["entity_id"] == entity_id
    _, decided = stack.http(f"/api/v1/investigations/{investigation}/reviews?status=decided")
    issuer_reviews = [
        item
        for item in json_object(decided)["items"]
        if item["source_record"]["external_id"] == "KZAP" and item["id"] != review["id"]
    ]
    assert len(issuer_reviews) == 1
    _, repeated_issuer = stack.http(f"/api/v1/reviews/{UUID(issuer_reviews[0]['id'])}")
    issuer_review = json_object(repeated_issuer)
    assert issuer_review["decision"]["entity_id"] == entity_id
    issuer_decision = UUID(issuer_review["decision"]["id"])
    assert (
        stack.sql(
            f"select actor_type, actor_id from match_decisions where id = '{issuer_decision}'"
        )
        == "system|graphx-kase-issuer-reuse/1"
    )
    assert len(issuer_review["candidates"]) == 1
    _, pending = stack.http(f"/api/v1/investigations/{investigation}/reviews?status=open")
    pending_records = [item["source_record"] for item in json_object(pending)["items"]]
    assert pending_records and all(record["record_type"] == "person" for record in pending_records)
    result_artifacts = {item["local_ref"]: item for item in result["payload"]["artifacts"]}

    rows = json.loads(
        stack.sql(f"""
        select json_agg(json_build_object(
            'id', claim.id, 'predicate', claim.predicate, 'kind', claim.kind,
            'basis', claim.temporal_basis, 'event_date', claim.qualifiers ->> 'event_date',
            'from', claim.valid_from, 'to', claim.valid_to,
            'from_precision', claim.valid_from_precision, 'to_precision', claim.valid_to_precision,
            'snapshot_at', claim.snapshot_at, 'claim_created_at', claim.created_at,
            'run_created_at', run.created_at,
            'job_created_at', job.created_at, 'checked_at', statement_timestamp(),
            'retrieved_at', artifact.retrieved_at,
            'object_type', target.record_type
        ))
        from source_job_results result
        join source_jobs job on job.id = result.source_job_id
        join processing_runs run on run.source_job_result_id = result.id
        join artifacts artifact on artifact.id = run.artifact_id
        join source_records record on record.processing_run_id = run.id
        join claims claim on claim.subject_source_record_id = record.id
        left join source_records target on target.id = claim.object_source_record_id
        where result.source_job_id = '{job}' and claim.predicate <> 'name';
    """)
    )
    expected = {
        "role_termination": ("event", "explicit", "2024-04-03", None, "organization", NOTICE),
        "expected_organization_role": ("attribute", "unknown", None, None, None, NOTICE),
        "organization_role": (
            "relationship",
            "snapshot",
            None,
            "2021-12-31",
            "organization",
            ANNUAL,
        ),
    }
    if synthetic:
        expected["role_appointment"] = (
            "event",
            "explicit",
            "2024-04-04",
            None,
            "organization",
            NOTICE,
        )
    assert len(rows) == len(expected)
    for row in rows:
        kind, basis, event_date, snapshot_date, object_type, document = expected.pop(
            row["predicate"]
        )
        assert (
            row["kind"],
            row["basis"],
            row["event_date"],
            row["object_type"],
        ) == (kind, basis, event_date, object_type)
        snapshot_at = f"{snapshot_date}T00:00:00Z" if snapshot_date else None
        if snapshot_at is None:
            assert row["snapshot_at"] is None
        else:
            assert datetime.fromisoformat(row["snapshot_at"]) == datetime.fromisoformat(snapshot_at)
        assert row["from"] is row["to"] is None
        assert row["from_precision"] == row["to_precision"] == "unknown"
        _, body = stack.http(f"/api/v1/claims/{UUID(row['id'])}/evidence")
        evidence = json_object(body)
        claim = evidence["claim"]
        assert claim["qualifiers"].get("event_date") == event_date
        if row["predicate"] == "expected_organization_role":
            assert claim["qualifiers"]["status"] == "expected"
        temporal = claim["temporal"]
        assert temporal == {
            "valid_from": None,
            "valid_to": None,
            "valid_from_precision": "unknown",
            "valid_to_precision": "unknown",
            "temporal_basis": basis,
            "snapshot_at": snapshot_at,
        }
        locator = evidence["evidence_locator"]
        assert locator["page_number"] == document.page and locator["fragment"]
        artifact = evidence["artifact"]
        assert artifact["kind"] == "document" and artifact["source_uri"] == document.uri
        retrieved_at = datetime.fromisoformat(artifact["retrieved_at"])
        assert retrieved_at == datetime.fromisoformat(row["retrieved_at"])
        assert retrieved_at == datetime.fromisoformat(
            result_artifacts[document.ref]["retrieved_at"]
        )
        system_time = datetime.fromisoformat(row["claim_created_at"])
        assert system_time == datetime.fromisoformat(row["run_created_at"])
        assert datetime.fromisoformat(row["job_created_at"]) <= system_time
        assert system_time <= datetime.fromisoformat(row["checked_at"])
        if document is NOTICE:
            assert datetime.fromisoformat(artifact["published_at"]) == NOTICE.published_at
            assert NOTICE.published_at < retrieved_at
        else:
            assert artifact.get("published_at") is None
        stack.download(
            artifact["content_url"],
            (directory / document.filename).read_bytes(),
            artifact,
            "application/pdf",
        )
    assert not expected

    chair_name = "Alice Example" if synthetic else "Mazhit Sharipov"
    (chair,) = [
        item
        for item in json_object(pending)["items"]
        if item["source_record"]["display_name"] == chair_name
    ]
    chair_review_id = UUID(chair["id"])
    _, chair_review = stack.http(f"/api/v1/reviews/{chair_review_id}")
    _, decision = stack.http(
        f"/api/v1/reviews/{chair_review_id}/decision",
        data={
            "decision": "none_of_above",
            "candidate_id": None,
            "expected_version": json_object(chair_review)["lock_version"],
            "reason": None,
        },
    )
    chair_entity_id = json_object(decision)["resolved_entity_id"]

    _, created = stack.http(
        "/api/v1/investigations",
        data={"subject": {"type": "organization", "name": "KZAP"}, "limits": {"sources": ["kase"]}},
        expected_status=202,
    )
    repeated = str(UUID(json_object(created)["id"]))
    _, discovery = await receive(commands)
    _, result = await receive(results)
    check_lineage(discovery, result, repeated)
    stack.committed(result, applied=True, status="succeeded")
    issuer = stack.review(repeated)
    (candidate,) = [
        candidate for candidate in issuer["candidates"] if candidate["entity"]["id"] == entity_id
    ]
    stack.http(
        f"/api/v1/reviews/{UUID(issuer['id'])}/decision",
        data={
            "decision": "select_candidate",
            "candidate_id": candidate["id"],
            "expected_version": issuer["lock_version"],
            "reason": None,
        },
    )
    _, enrichment = await receive(commands)
    _, result = await receive(results)
    check_lineage(enrichment, result, repeated)
    stack.committed(result, applied=True, status="succeeded")
    _, decided = stack.http(f"/api/v1/investigations/{repeated}/reviews?status=decided")
    (chair,) = [
        item
        for item in json_object(decided)["items"]
        if item["source_record"]["display_name"] == chair_name
    ]
    _, repeated_chair = stack.http(f"/api/v1/reviews/{UUID(chair['id'])}")
    chair_review = json_object(repeated_chair)
    assert chair_review["decision"]["entity_id"] == chair_entity_id
    (chair_candidate,) = chair_review["candidates"]
    assert chair_candidate["features"][0]["code"] == "repeated_kase_person"

    for basis, derived in (
        (json_object(resolution), issuer_review),
        (json_object(decision)["review"], chair_review),
    ):
        stack.http(
            f"/api/v1/reviews/{UUID(basis['id'])}/decision/revert",
            data={"expected_version": basis["lock_version"], "reason": "Fixture correction"},
        )
        _, response = stack.http(f"/api/v1/reviews/{UUID(derived['id'])}")
        reopened = json_object(response)
        assert reopened["status"] == "open" and reopened["decision"] is None
        assert reopened["decision_history"][-1]["decision"] == "revert"
        assert not any(
            feature["code"] in {"repeated_kase_issuer", "repeated_kase_person"}
            for candidate in reopened["candidates"]
            for feature in candidate["features"]
        )


async def check_icij(
    stack: Stack,
    browser: str,
    commands: AbstractQueue,
    results: AbstractQueue,
    events: AbstractExchange,
    original: bytes,
) -> None:
    print("ICIJ: browser to ZIP evidence, Officer type confirmation and manual review", flush=True)
    browser_run = asyncio.create_task(asyncio.to_thread(stack.browser, browser, "icij"))
    _, command = await receive(commands)
    original_delivery, result = await receive(results)
    investigation = await browser_run
    job = check_lineage(command, result, investigation)
    assert command["payload"]["source"] == "icij"
    assert result["payload"]["outcome"] == "succeeded" and result["payload"]["manifest"]
    stack.committed(result, applied=True, status="succeeded")
    assert stack.counts(job) == {
        "receipts": 1,
        "inbox": 1,
        "artifacts": 2,
        "runs": 1,
        "records": 2,
        "claims": 2,
        "outbox": 1,
    }
    record_ids = stack.sql(f"""
        select claim.id, record.external_id, record.id from source_job_results result
        join processing_runs run on run.source_job_result_id = result.id
        join source_records record on record.processing_run_id = run.id
        join claims claim on claim.subject_source_record_id = record.id
        where result.source_job_id = '{job}' order by record.external_id;
    """)
    before: dict[str, dict[str, Any]] = {}
    officer_ids: dict[str, str] = {}
    officer_claim_ids: dict[str, str] = {}
    with ZipFile(io.BytesIO(original)) as archive:
        rows = list(DictReader(io.StringIO(archive.read(CSV_NAME).decode())))
    for row, line in enumerate(record_ids.splitlines(), start=6):
        claim_id, external_id, record_id = line.split("|")
        officer_ids[external_id] = str(UUID(record_id))
        officer_claim_ids[external_id] = str(UUID(claim_id))
        _, body = stack.http(f"/api/v1/claims/{UUID(claim_id)}/evidence")
        evidence = json_object(body)
        before[claim_id] = evidence
        assert evidence["source_record"]["source_code"] == "icij"
        assert evidence["source_record"]["record_type"] == "Officer"
        assert evidence["source_record"]["external_id"] == external_id == str(99000000 + row - 1)
        assert evidence["source_record"]["raw_data"] == rows[row - 2]
        assert evidence["claim"]["normalized_value"] == "ada fixture"
        assert evidence["claim"]["qualifiers"]["icij_name_search"] == {
            "version": "icij-name-search/1.2.0",
            "methods": ["exact"],
        }
        assert evidence["evidence_locator"] == {"csv_file": CSV_NAME, "csv_row": row}
        assert {key: value for key, value in evidence["processing"].items() if key != "id"} == {
            "schema_version": "icij-officer/1",
            "adapter_version": "icij-adapter/1.3.0",
            "parser_version": "icij-officers-csv/1.0.0",
            "mapping_version": "icij-officer-mapper/1.3.0",
            "normalization_version": "icij-name-normalization/1.0.0",
        }
        artifact = evidence["artifact"]
        assert artifact["source_uri"] == ARCHIVE_URL
        stack.download(artifact["content_url"], original, artifact, "application/zip")

    assert stack.status(investigation)["pending_review_count"] == 0
    assert stack.status(investigation)["pending_officer_record_id"] in officer_ids.values()
    person_path = (
        f"/api/v1/investigations/{investigation}/records/{officer_ids['99000005']}/officer-type"
    )
    stack.http(
        person_path,
        data={"entity_type": "person", "basis_claim_id": officer_claim_ids["99000006"]},
        method="PUT",
        expected_status=400,
    )
    await asyncio.to_thread(stack.browser, browser, "icij-confirmation", investigation)
    assert stack.status(investigation)["pending_review_count"] == 1
    assert "pending_officer_record_id" not in stack.status(investigation)
    review = stack.review(investigation)
    assert review["status"] == "open" and review["decision"] is None
    assert review["source_record"]["id"] == officer_ids["99000005"]
    assert review["source_record"]["record_type"] == "Officer"
    assert review["source_record"]["confirmed_officer_type"] == "person"
    person_reason = "Синтетическая биография подтверждает персону."
    assert review["source_record"]["officer_type_reason"] == person_reason
    assert review["source_record"]["officer_type_basis_claim_id"] == officer_claim_ids["99000005"]
    assert any(candidate["recommendation"] == "review" for candidate in review["candidates"])
    assert all(candidate["recommendation"] != "auto_link" for candidate in review["candidates"])
    _, body = stack.http(f"/api/v1/investigations/{investigation}/records?source_code=icij")
    company = next(
        item for item in json_object(body)["items"] if item["id"] == officer_ids["99000006"]
    )
    assert company["confirmed_officer_type"] == "organization"
    assert company["review_id"] is None and company["entity_id"] is None
    assert (
        stack.sql(f"""
        select reason is null, basis_url from icij_officer_type_confirmations
        where source_record_id = '{officer_ids["99000006"]}';
    """)
        == "t|https://example.test/registry"
    )

    stack.http(
        person_path,
        data={
            "entity_type": "person",
            "reason": person_reason,
            "basis_claim_id": officer_claim_ids["99000005"],
        },
        method="PUT",
        expected_status=204,
    )
    await publish(events, original_delivery)
    replayed_delivery, _ = await receive(results)
    assert replayed_delivery.body == original_delivery.body
    stack.committed(result, duplicate=True)
    assert stack.review(investigation) == review
    assert stack.counts(job)["records"] == stack.counts(job)["claims"] == 2
    for claim_id, evidence in before.items():
        _, body = stack.http(f"/api/v1/claims/{UUID(claim_id)}/evidence")
        assert json_object(body) == evidence

    await asyncio.to_thread(stack.browser, browser, "icij-decision", investigation)
    review = stack.review(investigation)
    assert review["status"] == "decided" and review["decision"]["decision"] == "select_candidate"
    status = stack.status(investigation)
    assert status["pending_review_count"] == 0
    assert status["root_entity_id"] == review["decision"]["entity_id"]
    entity_id = status["root_entity_id"]

    repeated = stack.create(["icij"], name="Ada Fixture")
    _, repeat_command = await receive(commands)
    _, repeat_result = await receive(results)
    check_lineage(repeat_command, repeat_result, repeated)
    stack.committed(repeat_result, applied=True, status="succeeded")
    _, graph = stack.http(f"/api/v1/investigations/{repeated}/graph")
    assert json_object(graph)["incomplete"] is True
    _, records = stack.http(f"/api/v1/investigations/{repeated}/records?source_code=icij")
    assert {row["external_id_preview"] for row in json_object(records)["items"]} == {
        "99000005",
        "99000006",
    }
    (repeated_person,) = [
        row for row in json_object(records)["items"] if row["external_id_preview"] == "99000005"
    ]
    stack.http(
        f"/api/v1/investigations/{repeated}/records/{UUID(repeated_person['id'])}/officer-type",
        data={"entity_type": "person", "basis_url": "https://example.test/biography"},
        method="PUT",
        expected_status=204,
    )
    repeated_review = stack.review(repeated)
    assert repeated_review["status"] == "decided"
    assert repeated_review["decision"]["entity_id"] == entity_id
    (repeated_candidate,) = repeated_review["candidates"]
    assert repeated_candidate["features"][0]["code"] == "repeated_icij_officer"
    repeated_status = stack.status(repeated)
    assert repeated_status["root_entity_id"] == entity_id
    assert repeated_status["requires_action"] is False
    _, graph = stack.http(f"/api/v1/investigations/{repeated}/graph")
    assert json_object(graph)["incomplete"] is False
    _, timeline = stack.http(f"/api/v1/investigations/{repeated}/timeline")
    assert json_object(timeline)["items"] == []

    investigation = stack.create(["icij"], name="Graphx-fixture Absent")
    _, command = await receive(commands)
    _, result = await receive(results)
    job = check_lineage(command, result, investigation)
    assert result["payload"]["outcome"] == "not_found"
    stack.committed(result, applied=True, status="not_found")
    assert stack.counts(job)["records"] == stack.counts(job)["claims"] == 0
    stack.verify_raw_result(job, result, original, "application/zip")

    dotted_name = "İpek Graphx-fixture"
    investigation = stack.create(["icij"], name=dotted_name)
    _, command = await receive(commands)
    _, result = await receive(results)
    job = check_lineage(command, result, investigation)
    assert command["payload"]["query"]["name"] == dotted_name
    assert result["payload"]["outcome"] == "succeeded"
    stack.committed(result, applied=True, status="succeeded")
    assert (
        stack.sql(f"""
        select record.external_id || '|'
            || (claim.qualifiers -> 'icij_name_search' -> 'methods' ->> 0)
        from source_job_results result
        join processing_runs run on run.source_job_result_id = result.id
        join source_records record on record.processing_run_id = run.id
        join claims claim on claim.subject_source_record_id = record.id
        where result.source_job_id = '{job}' order by record.external_id;
    """)
        == "99000003|exact\n99000004|spelling_variant"
    )
    _, body = stack.http(f"/api/v1/investigations/{investigation}/records?source_code=icij")
    pending = json_object(body)["items"]
    assert len(pending) == 2 and all("confirmed_officer_type" not in row for row in pending)
    record = next(row for row in pending if row["external_id_preview"] == "99000003")
    path = f"/api/v1/investigations/{investigation}/records/{UUID(record['id'])}/officer-type"
    classification = {"entity_type": "person", "reason": "Synthetic biography confirms the type."}

    def confirm(path: str, data: dict[str, Any]) -> int:
        try:
            stack.http(path, data=data, method="PUT", expected_status=204)
        except HTTPError as error:
            with error:
                return error.code
        return 204

    assert confirm(path.replace(investigation, str(uuid4())), classification) == 404
    assert confirm(path, {**classification, "reason": "   "}) == 400
    assert stack.status(investigation)["pending_review_count"] == 0
    assert await asyncio.gather(
        asyncio.to_thread(confirm, path, classification),
        asyncio.to_thread(confirm, path, classification),
    ) == [204, 204]
    assert confirm(path, {**classification, "entity_type": "organization"}) == 409
    assert stack.status(investigation)["pending_review_count"] == 1
    stack.sql(f"""
        update investigations set status = 'cancelled', completed_at = now()
        where id = '{investigation}';
    """)
    assert stack.status(investigation)["status"] == "cancelled"
    assert confirm(path, classification) == 204
    other = next(row for row in pending if row["external_id_preview"] == "99000004")
    other_path = f"/api/v1/investigations/{investigation}/records/{UUID(other['id'])}/officer-type"
    assert confirm(other_path, classification) == 409


async def check_icij_failure(
    stack: Stack,
    store: SnapshotStore,
    checksum: str,
    commands: AbstractQueue,
    results: AbstractQueue,
    events: AbstractExchange,
    dlq: AbstractQueue,
) -> None:
    print("ICIJ: missing active snapshot, business retry and rejected result DLQ", flush=True)
    pointer = store.directory / "active"
    pointer.unlink()
    investigation = stack.create(["icij"], name="Élia Graphx-fixture")
    _, command = await receive(commands)
    _, failure = await receive(results)
    job = check_lineage(command, failure, investigation)
    assert failure["type"] == FAILED_ROUTING_KEY
    assert failure["payload"]["error"]["code"] == "SOURCE_UNAVAILABLE"
    assert failure["payload"]["error"]["classification"] == "transient"
    stack.committed(failure, applied=True, status="retry_wait")
    assert (
        stack.sql(f"""
        select next_attempt_at > last_error_at from source_jobs where id = '{job}';
    """)
        == "t"
    )
    pointer.write_text(checksum + "\n", encoding="ascii")
    # Make the scheduled attempt due without waiting for randomized production backoff.
    stack.sql(f"update source_jobs set next_attempt_at = now() where id = '{job}';")
    _, retry = await receive(commands)
    _, result = await receive(results)
    assert (
        retry["message_id"] != command["message_id"]
        and retry["causation_id"] == failure["message_id"]
    )
    assert retry["root_command_id"] == command["root_command_id"] == result["root_command_id"]
    assert result["causation_id"] == retry["message_id"]
    assert retry["payload"]["job_id"] == job == result["payload"]["job_id"]
    assert retry["payload"]["attempt_no"] == result["payload"]["attempt_no"] == 2
    assert result["payload"]["outcome"] == "succeeded"
    stack.committed(result, applied=True, status="succeeded")

    before = stack.counts(job)
    result["message_id"] = str(uuid4())
    result["payload"]["digest"] = "0" * 64
    tampered = json.dumps(result).encode()
    await events.publish(
        aio_pika.Message(
            tampered,
            message_id=result["message_id"],
            correlation_id=investigation,
            type=COMPLETED_ROUTING_KEY,
            content_type="application/json",
            delivery_mode=aio_pika.DeliveryMode.PERSISTENT,
        ),
        routing_key=COMPLETED_ROUTING_KEY,
        mandatory=True,
    )
    async with asyncio.timeout(15):
        while (dead := await dlq.get(fail=False, timeout=5)) is None:
            await asyncio.sleep(0.1)
        assert dead.routing_key == "core.events.dlq" and dead.body == tampered
        await dead.ack()
    assert stack.counts(job) == before


async def wait_for_broker_consumer(connection: AbstractConnection, queue: str) -> None:
    async with asyncio.timeout(35):
        while True:
            # RabbitMQ closes the channel used to inspect a queue that does not yet exist.
            async with await connection.channel() as probe:
                try:
                    state = await probe.get_queue(queue, ensure=True)
                except aio_pika.exceptions.ChannelNotFoundEntity:
                    pass
                else:
                    if state.declaration_result.consumer_count:
                        return
            await asyncio.sleep(0.1)


def main() -> None:
    if not __debug__:
        raise RuntimeError("Run the E2E with Python assertions enabled")
    if sys.argv[1:] == ["--worker"]:
        asyncio.run(worker())
        return
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--browser", required=True, help="path to local Chromium, Chrome or Edge")
    parser.add_argument(
        "--icij", action="store_true", help="also run the offline ICIJ vertical slice"
    )
    parser.add_argument("--kase", action="store_true", help="run the KASE vertical slice")
    parser.add_argument("--kase-documents", type=Path, help="directory with the public KZAP PDFs")
    args = parser.parse_args()
    if (args.kase_documents and not args.kase) or (args.kase and args.icij):
        parser.error("--kase-documents requires --kase, and --kase runs separately from --icij")
    browser = shutil.which(args.browser)
    if browser is None:
        parser.error("the Chromium executable was not found")
    with TemporaryDirectory(prefix="graphx-fixture-e2e-") as temporary, ExitStack() as cleanup:
        stack = Stack(Path(temporary), cleanup)
        try:
            kase_documents = None
            synthetic_kase = args.kase and args.kase_documents is None
            if synthetic_kase:
                kase_documents = stack.directory / "kase"
                write_kase_fixture(kase_documents)
            elif args.kase_documents is not None:
                kase_documents = args.kase_documents.resolve()
            stack.start()
            asyncio.run(
                check_slice(
                    stack,
                    browser,
                    include_icij=args.icij,
                    kase_documents=kase_documents,
                    synthetic_kase=synthetic_kase,
                )
            )
        except Exception:
            for path in sorted(stack.directory.glob("*.log")):
                print(f"{path.name} (last 20 lines)", file=sys.stderr)
                print(
                    "\n".join(
                        path.read_text(encoding="utf-8", errors="replace").splitlines()[-20:]
                    ),
                    file=sys.stderr,
                )
            raise
    print("GraphX fixture E2E passed")


if __name__ == "__main__":
    main()
