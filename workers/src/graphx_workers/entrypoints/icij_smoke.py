"""Probe public ICIJ reconciliation and report source availability as JSON."""

import argparse
import json
from dataclasses import asdict, dataclass
from datetime import UTC, datetime
from http.client import HTTPException, HTTPResponse
from queue import Empty, Queue
from threading import Thread
from typing import Never
from urllib.error import HTTPError, URLError
from urllib.request import ProxyHandler, Request, build_opener

from graphx_workers.contracts.errors import ErrorCode
from graphx_workers.sources.icij.http import NoRedirects, parse_retry_after

_RECONCILE_URL = "https://offshoreleaks.icij.org/api/v1/reconcile"
_QUERY = {"query": "WINTRIS INC.", "type": "Entity", "limit": 1}
_EXPECTED_ID = "10206223"
_MAX_RESPONSE_BYTES = 16 * 1024
_IO_TIMEOUT = 5
_PROBE_TIMEOUT = 10


@dataclass(frozen=True)
class Observation:
    state: str
    error_code: str | None = None
    retry_after_seconds: int | None = None


_TIMEOUT = Observation("unavailable", ErrorCode.SOURCE_TIMEOUT)
_FORMAT_CHANGED = Observation("degraded", ErrorCode.SOURCE_FORMAT_CHANGED)
_NETWORK_ERROR = Observation("unavailable", ErrorCode.SOURCE_NETWORK_ERROR)


def _reject_json_constant(_: str) -> Never:
    raise ValueError("Non-standard JSON constant")


def _check_response(body: bytes) -> Observation:
    if len(body) > _MAX_RESPONSE_BYTES:
        return _FORMAT_CHANGED
    try:
        payload = json.loads(body, parse_constant=_reject_json_constant)
    except ValueError, RecursionError:
        return _FORMAT_CHANGED
    if not isinstance(payload, dict) or not isinstance(results := payload.get("result"), list):
        return _FORMAT_CHANGED
    if not results:
        return Observation("degraded", "EXPECTED_MATCH_MISSING")
    if len(results) != 1 or not isinstance(candidate := results[0], dict):
        return _FORMAT_CHANGED
    identifier = candidate.get("id")
    name = candidate.get("name")
    if type(identifier) not in (str, int) or not isinstance(name, str) or not name.strip():
        return _FORMAT_CHANGED
    if str(identifier) != _EXPECTED_ID:
        return Observation("degraded", "EXPECTED_MATCH_MISSING")
    return Observation("healthy")


def _read_response(response: HTTPResponse) -> Observation:
    if response.status not in (200, 201):
        return _FORMAT_CHANGED
    content_types = response.headers.get_all("Content-Type", [])
    if len(content_types) != 1 or response.headers.get_content_type() != "application/json":
        return _FORMAT_CHANGED

    content_encodings = response.headers.get_all("Content-Encoding", [])
    if content_encodings and [value.strip().lower() for value in content_encodings] != ["identity"]:
        return _FORMAT_CHANGED
    transfer_encodings = response.headers.get_all("Transfer-Encoding", [])
    if transfer_encodings and [value.lower() for value in transfer_encodings] != ["chunked"]:
        return _FORMAT_CHANGED

    content_lengths = response.headers.get_all("Content-Length", [])
    expected_length = None
    if content_lengths:
        declared = content_lengths[0].strip(" \t")
        if (
            len(content_lengths) != 1
            or transfer_encodings
            or len(declared) > 10
            or not declared.isascii()
            or not declared.isdecimal()
        ):
            return _FORMAT_CHANGED
        expected_length = int(declared)
        if expected_length > _MAX_RESPONSE_BYTES:
            return _FORMAT_CHANGED

    buffer = bytearray(_MAX_RESPONSE_BYTES + 1)
    size = response.readinto(buffer)
    if expected_length is not None and size != expected_length:
        return _NETWORK_ERROR
    return _check_response(bytes(buffer[:size]))


def _query_source() -> Observation:
    request = Request(
        _RECONCILE_URL,
        data=json.dumps(_QUERY).encode(),
        headers={
            "Accept": "application/json",
            "Accept-Encoding": "identity",
            "Content-Type": "application/json",
        },
    )
    try:
        opener = build_opener(ProxyHandler({}), NoRedirects())
        with opener.open(request, timeout=_IO_TIMEOUT) as response:
            return _read_response(response)
    except HTTPError as error:
        with error:
            if error.code == 429:
                return Observation(
                    "degraded",
                    ErrorCode.SOURCE_RATE_LIMITED,
                    parse_retry_after(error.headers.get("Retry-After")),
                )
            if error.code in (408, 504):
                return _TIMEOUT
            if 500 <= error.code < 600:
                return Observation("unavailable", ErrorCode.SOURCE_UNAVAILABLE)
            return Observation("action_required", ErrorCode.SOURCE_ACCESS_DENIED)
    except TimeoutError:
        return _TIMEOUT
    except (HTTPException, OSError) as error:
        if isinstance(error, URLError) and isinstance(error.reason, TimeoutError):
            return _TIMEOUT
        return _NETWORK_ERROR


def _probe() -> Observation:
    observations: Queue[Observation] = Queue(maxsize=1)

    def run() -> None:
        observations.put(_query_source())

    Thread(target=run, daemon=True).start()
    try:
        return observations.get(timeout=_PROBE_TIMEOUT)
    except Empty:
        return _TIMEOUT


def main() -> int:
    argparse.ArgumentParser(description=__doc__).parse_args()
    observation = _probe()
    print(
        json.dumps(
            {
                "source": "icij",
                "operation": "reconcile_entity",
                "observed_at": datetime.now(UTC).isoformat(),
                **asdict(observation),
            }
        )
    )
    return 0 if observation.state == "healthy" else 1


if __name__ == "__main__":
    raise SystemExit(main())
