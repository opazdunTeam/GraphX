"""Run the first GraphX vertical slice against isolated local services."""

import argparse
import asyncio
import hashlib
import json
import os
import shutil
import socket
import subprocess
import sys
from collections.abc import Callable
from contextlib import ExitStack
from copy import copy
from dataclasses import replace
from pathlib import Path
from tempfile import TemporaryDirectory
from time import monotonic, sleep
from typing import Any
from urllib.error import URLError
from urllib.request import ProxyHandler, Request, build_opener
from uuid import UUID, uuid4

import aio_pika
import boto3  # type: ignore[import-untyped]
from aio_pika.abc import (
    AbstractConnection,
    AbstractExchange,
    AbstractIncomingMessage,
    AbstractQueue,
)
from botocore.config import Config  # type: ignore[import-untyped]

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
from graphx_workers.sources.fixture import FixtureAdapter
from graphx_workers.sources.fixture.client import FixtureCase, FixtureClient, FixtureResponse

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


async def worker() -> None:
    settings = WorkerSettings(worker_kind=WorkerKind.SOURCE)
    await run_source_worker(
        settings,
        configure_logging(settings.log_level, settings.log_format),
        registrations=(
            AdapterRegistration(adapter=FixtureAdapter()),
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

    def start_process(self, name: str) -> None:
        command = [str(self.directory / self.binary_name(name))]
        if name == "worker":
            command = [sys.executable, str(Path(__file__).resolve()), "--worker"]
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

    def http(self, path: str, *, data: dict[str, Any] | None = None) -> tuple[Any, bytes]:
        headers = {}
        body = None
        if data is not None:
            body = json.dumps(data).encode()
            headers = {"Content-Type": "application/json", "Idempotency-Key": str(uuid4())}
        assert path.startswith("/api/v1/"), path
        with HTTP.open(Request(self.api + path, body, headers), timeout=5) as response:
            assert response.status == (202 if data is not None else 200), response.status
            return response.headers, response.read()

    def create(self, sources: list[str], case: str = "success") -> str:
        _, body = self.http(
            "/api/v1/investigations",
            data={
                "subject": {
                    "type": "person",
                    "name": "Ada Fixture",
                    "identifiers": {"fixture_case": case},
                },
                "limits": {"sources": sources},
            },
        )
        return str(UUID(json.loads(body)["id"]))

    def status(self, investigation: str) -> dict[str, Any]:
        _, body = self.http(f"/api/v1/investigations/{investigation}/status")
        return json_object(body)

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

    def download(self, path: str, original: bytes, artifact: dict[str, Any]) -> None:
        headers, body = self.http(path)
        digest = hashlib.sha256(original).hexdigest()
        assert body == original
        assert artifact["sha256"] == digest and artifact["byte_size"] == len(original)
        assert headers["ETag"] == f'"{digest}"'
        assert headers["Content-Disposition"] == "attachment"
        assert headers.get_content_type() == "application/json"

    def verify_raw_result(self, job: str, result: dict[str, Any], original: bytes) -> None:
        (artifact,) = result["payload"]["artifacts"]
        assert artifact["kind"] == "raw_response"
        artifact_id = self.sql(f"""
            select link.artifact_id from source_job_result_artifacts link
            join source_job_results result on result.id = link.source_job_result_id
            where result.source_job_id = '{job}' and link.role = 'raw_response';
        """)
        self.download(f"/api/v1/artifacts/{UUID(artifact_id)}/content", original, artifact)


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


async def check_slice(stack: Stack, browser: str) -> None:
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
        stack.start_process("worker")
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

        print("success: browser → outbox → worker → ingestion → evidence", flush=True)
        investigation = await asyncio.to_thread(stack.browser, browser, "success")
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
    args = parser.parse_args()
    browser = shutil.which(args.browser)
    if browser is None:
        parser.error("the Chromium executable was not found")
    with TemporaryDirectory(prefix="graphx-fixture-e2e-") as temporary, ExitStack() as cleanup:
        stack = Stack(Path(temporary), cleanup)
        try:
            stack.start()
            asyncio.run(check_slice(stack, browser))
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
