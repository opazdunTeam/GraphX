import io
import json
from collections.abc import Iterator
from contextlib import contextmanager
from datetime import UTC, datetime, tzinfo
from email.message import Message
from http.client import HTTPResponse
from threading import Event
from unittest.mock import Mock
from urllib.error import HTTPError, URLError
from urllib.request import HTTPSHandler, ProxyHandler, Request, build_opener

import pytest

from graphx_workers.contracts.errors import ErrorCode
from graphx_workers.entrypoints import icij_smoke
from graphx_workers.sources.icij import http
from graphx_workers.sources.icij.http import NoRedirects


@pytest.mark.parametrize(
    ("body", "state", "code"),
    [
        (b'{"result":[{"id":"10206223","name":"Synthetic name"}]}', "healthy", None),
        (b'{"result":[{"id":10206223,"name":"Synthetic name"}]}', "healthy", None),
        (b'{"result":[]}', "degraded", "EXPECTED_MATCH_MISSING"),
        (b'{"result":[{"id":999,"name":"Synthetic name"}]}', "degraded", "EXPECTED_MATCH_MISSING"),
        (b'{"result":[{"id":"10206223"}]}', "degraded", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b'{"result":{}}', "degraded", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b'{"result":', "degraded", ErrorCode.SOURCE_FORMAT_CHANGED),
        (
            b'{"result":[{"id":"10206223","name":"Synthetic name","score":NaN}]}',
            "degraded",
            ErrorCode.SOURCE_FORMAT_CHANGED,
        ),
        (b" " * (16 * 1024 + 1), "degraded", ErrorCode.SOURCE_FORMAT_CHANGED),
    ],
)
def test_response_validation(body: bytes, state: str, code: str | None) -> None:
    observation = icij_smoke._check_response(body)
    assert (observation.state, observation.error_code) == (state, code)


@pytest.mark.parametrize("content_type", ["application/json; charset=utf-8", "text/html"])
def test_query_sends_one_bounded_public_request(
    monkeypatch: pytest.MonkeyPatch, content_type: str
) -> None:
    response = Mock(spec=HTTPResponse)
    response.status = 201
    response.headers = Message()
    response.headers["Content-Type"] = content_type

    def read_body(buffer: bytearray) -> int:
        body = b'{"result":[{"id":"10206223","name":"Synthetic name"}]}'
        assert len(buffer) == 16 * 1024 + 1
        buffer[: len(body)] = body
        return len(body)

    response.readinto.side_effect = read_body
    calls = []

    @contextmanager
    def open_request(request: Request, *, timeout: float) -> Iterator[HTTPResponse]:
        calls.append(request)
        assert timeout == 5
        assert request.full_url == "https://offshoreleaks.icij.org/api/v1/reconcile"
        assert request.get_method() == "POST"
        assert request.get_header("Accept-encoding") == "identity"
        assert request.get_header("Authorization") is None
        assert request.get_header("Cookie") is None
        assert isinstance(request.data, bytes)
        assert json.loads(request.data) == {"query": "WINTRIS INC.", "type": "Entity", "limit": 1}
        yield response

    def opener(proxy: ProxyHandler, handler: NoRedirects) -> Mock:
        assert not hasattr(proxy, "https_open")
        assert type(handler) is NoRedirects
        return Mock(open=open_request)

    monkeypatch.setattr(icij_smoke, "build_opener", opener)
    result = icij_smoke._query_source()
    assert len(calls) == 1
    if content_type.startswith("application/json"):
        assert result.state == "healthy"
        assert response.readinto.call_count == 1
    else:
        assert result.error_code == ErrorCode.SOURCE_FORMAT_CHANGED
        response.readinto.assert_not_called()


@pytest.mark.parametrize(
    ("headers", "code"),
    [
        (b"", None),
        (b"Content-Length: 54\r\n", None),
        (b"Content-Length: 54 \t\r\n", None),
        (b"Content-Length: 72\r\n", ErrorCode.SOURCE_NETWORK_ERROR),
        (b"Content-Length: 65536\r\n", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b"Content-Length: invalid\r\n", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b"Content-Length: 54\r\nContent-Length: 72\r\n", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b"Content-Length: 54\r\nTransfer-Encoding: chunked\r\n", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b"Content-Type: text/html\r\n", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b"Content-Encoding: gzip\r\n", ErrorCode.SOURCE_FORMAT_CHANGED),
        (b"Content-Encoding: identity\r\n", None),
        (b"Transfer-Encoding: gzip, chunked\r\n", ErrorCode.SOURCE_FORMAT_CHANGED),
        (
            b"Transfer-Encoding: gzip\r\nTransfer-Encoding: chunked\r\n",
            ErrorCode.SOURCE_FORMAT_CHANGED,
        ),
    ],
)
def test_response_framing(headers: bytes, code: ErrorCode | None) -> None:
    body = b'{"result":[{"id":"10206223","name":"Synthetic name"}]}'
    wire = b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n" + headers + b"\r\n" + body
    with HTTPResponse(Mock(makefile=Mock(return_value=io.BytesIO(wire)))) as response:
        response.begin()
        assert icij_smoke._read_response(response).error_code == code


def test_response_accepts_chunked_json() -> None:
    wire = (
        b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: Chunked\r\n\r\n"
        b'36\r\n{"result":[{"id":"10206223","name":"Synthetic name"}]}\r\n0\r\n\r\n'
    )
    with HTTPResponse(Mock(makefile=Mock(return_value=io.BytesIO(wire)))) as response:
        response.begin()
        assert icij_smoke._read_response(response).state == "healthy"


def test_invalid_chunk_cannot_trigger_an_unbounded_read(monkeypatch: pytest.MonkeyPatch) -> None:
    class BoundedWire(io.BytesIO):
        def read(self, size: int | None = -1) -> bytes:
            assert size is not None and 0 <= size <= 16 * 1024 + 1
            return super().read(size)

    headers = (
        b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n"
    )
    wire = headers + b"-1\r\n" + b"X" * (16 * 1024 + 1) + b"\r\n0\r\n\r\n"
    with HTTPResponse(Mock(makefile=Mock(return_value=BoundedWire(wire)))) as response:
        response.begin()
        opener = Mock()
        opener.open.return_value = response
        monkeypatch.setattr(icij_smoke, "build_opener", Mock(return_value=opener))
        assert icij_smoke._query_source().error_code == ErrorCode.SOURCE_NETWORK_ERROR


@pytest.mark.parametrize("status", [301, 302, 303, 307, 308])
def test_opener_rejects_redirect_without_parsing_location(
    monkeypatch: pytest.MonkeyPatch, status: int
) -> None:
    response = Mock(
        closed=False,
        code=status,
        msg="redirect",
        info=Mock(return_value={"location": "https://[invalid"}),
    )
    https = HTTPSHandler()
    open_https = Mock(return_value=response)
    monkeypatch.setattr(https, "https_open", open_https)
    opener = build_opener(ProxyHandler({}), NoRedirects(), https)
    with pytest.raises(HTTPError) as rejected:
        opener.open("https://example.invalid", data=b"query")
    with rejected.value as error:
        assert error.code == status
    assert open_https.call_count == 1


@pytest.mark.parametrize(
    ("header", "seconds"),
    [
        ("120", 120),
        ("Sun, 06 Nov 1994 08:49:37 GMT", 60),
        ("Sunday, 06-Nov-94 08:49:37 GMT", 60),
        ("Sun Nov  6 08:49:37 1994", 60),
        ("Sun, 06 Nov 1994 08:49:37", None),
    ],
)
def test_retry_after_accepts_http_date_formats(
    monkeypatch: pytest.MonkeyPatch, header: str, seconds: int | None
) -> None:
    class FrozenDatetime:
        @staticmethod
        def now(tz: tzinfo | None = None) -> datetime:
            return datetime(1994, 11, 6, 8, 48, 37, tzinfo=UTC).astimezone(tz)

    monkeypatch.setattr(http, "datetime", FrozenDatetime)
    assert http.parse_retry_after(header) == seconds


@pytest.mark.parametrize(
    ("status", "state", "code", "retry_after"),
    [
        (302, "action_required", ErrorCode.SOURCE_ACCESS_DENIED, None),
        (403, "action_required", ErrorCode.SOURCE_ACCESS_DENIED, None),
        (429, "degraded", ErrorCode.SOURCE_RATE_LIMITED, 120),
        (503, "unavailable", ErrorCode.SOURCE_UNAVAILABLE, None),
        (504, "unavailable", ErrorCode.SOURCE_TIMEOUT, None),
    ],
)
def test_http_error_is_classified_without_a_retry(
    monkeypatch: pytest.MonkeyPatch,
    status: int,
    state: str,
    code: ErrorCode,
    retry_after: int | None,
) -> None:
    headers = Message()
    headers["Retry-After"] = "120"
    opener = Mock()
    opener.open.side_effect = HTTPError("https://example.invalid", status, "raw", headers, None)
    monkeypatch.setattr(icij_smoke, "build_opener", Mock(return_value=opener))
    assert icij_smoke._query_source() == icij_smoke.Observation(state, code, retry_after)
    assert opener.open.call_count == 1


@pytest.mark.parametrize(
    ("error", "code"),
    [
        (URLError("raw details"), ErrorCode.SOURCE_NETWORK_ERROR),
        (URLError(TimeoutError()), ErrorCode.SOURCE_TIMEOUT),
    ],
)
def test_transport_errors_are_classified(
    monkeypatch: pytest.MonkeyPatch, error: OSError, code: ErrorCode
) -> None:
    opener = Mock()
    opener.open.side_effect = error
    monkeypatch.setattr(icij_smoke, "build_opener", Mock(return_value=opener))
    assert icij_smoke._query_source() == icij_smoke.Observation("unavailable", code)


def test_probe_deadline_covers_a_stalled_request(monkeypatch: pytest.MonkeyPatch) -> None:
    release = Event()

    def stall() -> icij_smoke.Observation:
        release.wait()
        return icij_smoke.Observation("healthy")

    monkeypatch.setattr(icij_smoke, "_query_source", stall)
    monkeypatch.setattr(icij_smoke, "_PROBE_TIMEOUT", 0.01)
    try:
        assert icij_smoke._probe() == icij_smoke.Observation(
            "unavailable", ErrorCode.SOURCE_TIMEOUT
        )
    finally:
        release.set()


@pytest.mark.parametrize(
    ("observation", "exit_code"),
    [
        (icij_smoke.Observation("healthy"), 0),
        (icij_smoke.Observation("degraded", ErrorCode.SOURCE_RATE_LIMITED, 120), 1),
    ],
)
def test_cli_emits_only_diagnostic_fields(
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
    observation: icij_smoke.Observation,
    exit_code: int,
) -> None:
    monkeypatch.setattr("sys.argv", ["icij_smoke"])
    monkeypatch.setattr(icij_smoke, "_probe", lambda: observation)
    assert icij_smoke.main() == exit_code
    output = capsys.readouterr()
    assert output.err == ""
    record = json.loads(output.out)
    assert record.pop("observed_at").endswith("+00:00")
    assert record == {
        "source": "icij",
        "operation": "reconcile_entity",
        "state": observation.state,
        "error_code": observation.error_code,
        "retry_after_seconds": observation.retry_after_seconds,
    }
