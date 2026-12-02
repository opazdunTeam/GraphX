"""Fetch and atomically activate an ICIJ bulk snapshot outside the worker job path."""

import argparse
import sqlite3
import sys
from collections.abc import Generator
from contextlib import closing
from http.client import HTTPException
from queue import Empty, Full, Queue
from threading import Event, Thread
from time import monotonic
from urllib.error import HTTPError, URLError
from urllib.request import Request, build_opener

from graphx_workers.config import WorkerSettings
from graphx_workers.sdk import (
    AdapterError,
    ErrorCode,
    PermanentAdapterError,
    RateLimitedError,
    TransientAdapterError,
)
from graphx_workers.sources.icij.http import NoRedirects, parse_retry_after
from graphx_workers.sources.icij.snapshot import (
    ARCHIVE_URL,
    CHUNK_BYTES,
    SEARCH_INDEX_VERSION,
    SnapshotFormatError,
    SnapshotStore,
)

_IO_TIMEOUT = 15
_DOWNLOAD_TIMEOUT = 180


def _download(max_bytes: int) -> Generator[bytes]:
    # A socket timeout bounds idle I/O. The supervisor also bounds the entire download,
    # including DNS, response headers and incomplete reads that keep making progress.
    deadline = monotonic() + _DOWNLOAD_TIMEOUT
    pending: Queue[bytes | Exception | None] = Queue(maxsize=2)
    stopped = Event()

    def offer(item: bytes | Exception | None) -> bool:
        while not stopped.is_set():
            try:
                pending.put(item, timeout=0.1)
                return True
            except Full:
                continue
        return False

    def read() -> None:
        try:
            with closing(_read_download(max_bytes)) as chunks:
                for chunk in chunks:
                    if not offer(chunk):
                        return
        except Exception as error:
            offer(error)
        else:
            offer(None)

    Thread(target=read, name="icij-bulk-download", daemon=True).start()
    try:
        while (remaining := deadline - monotonic()) > 0:
            try:
                item = pending.get(timeout=remaining)
            except Empty:
                break
            if monotonic() >= deadline:
                break
            if item is None:
                return
            if isinstance(item, Exception):
                raise item
            yield item
        raise _timeout()
    finally:
        stopped.set()


def _read_download(max_bytes: int) -> Generator[bytes]:
    request = Request(ARCHIVE_URL, headers={"Accept": "application/zip"})
    try:
        with build_opener(NoRedirects()).open(request, timeout=_IO_TIMEOUT) as response:
            if response.status != 200 or response.headers.get_content_type() != "application/zip":
                raise SnapshotFormatError("ICIJ download did not return a ZIP")
            declared = response.headers.get("Content-Length")
            if declared is not None and (not declared.isascii() or not declared.isdecimal()):
                raise SnapshotFormatError("ICIJ download length is invalid")
            if declared is not None and (len(declared) > 10 or int(declared) > max_bytes):
                raise SnapshotFormatError("ICIJ download exceeds the configured byte limit")
            size = 0
            while True:
                chunk = response.read1(CHUNK_BYTES)
                if not chunk:
                    break
                size += len(chunk)
                if size > max_bytes:
                    raise SnapshotFormatError("ICIJ download exceeds the configured byte limit")
                yield chunk
            if declared is not None and size != int(declared):
                raise TransientAdapterError(
                    ErrorCode.SOURCE_NETWORK_ERROR, "ICIJ download was incomplete"
                )
    except HTTPError as error:
        try:
            if error.code == 429:
                raise RateLimitedError(
                    ErrorCode.SOURCE_RATE_LIMITED,
                    "ICIJ download was rate limited",
                    retry_after_seconds=parse_retry_after(error.headers.get("Retry-After")),
                ) from None
            if error.code in (408, 504):
                raise _timeout() from None
            if 500 <= error.code < 600:
                raise TransientAdapterError(
                    ErrorCode.SOURCE_UNAVAILABLE, "ICIJ download is unavailable"
                ) from None
            raise PermanentAdapterError(
                ErrorCode.SOURCE_ACCESS_DENIED, "ICIJ download was rejected"
            ) from None
        finally:
            error.close()
    except TimeoutError:
        raise _timeout() from None
    except (HTTPException, OSError) as error:
        if isinstance(error, URLError) and isinstance(error.reason, TimeoutError):
            raise _timeout() from None
        raise TransientAdapterError(
            ErrorCode.SOURCE_NETWORK_ERROR, "ICIJ download failed"
        ) from None


def _timeout() -> TransientAdapterError:
    return TransientAdapterError(ErrorCode.SOURCE_TIMEOUT, "ICIJ download timed out")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--reindex", action="store_true", help="rebuild from the cached official ZIP")
    mode.add_argument("--ensure", action="store_true", help="prepare the snapshot if needed")
    args = parser.parse_args()
    settings = WorkerSettings()
    store = SnapshotStore(settings.icij_snapshot_directory, settings.artifact_max_bytes)
    try:
        action = "snapshot active"
        if args.ensure:
            try:
                snapshot = store.get()
            except FileNotFoundError:
                with closing(_download(store.max_bytes)) as chunks:
                    snapshot = store.install(chunks)
            else:
                if snapshot.index_version != SEARCH_INDEX_VERSION:
                    snapshot = store.reindex_active()
        elif args.reindex:
            snapshot = store.reindex_active()
            action = "index rebuilt"
        else:
            with closing(_download(store.max_bytes)) as chunks:
                snapshot = store.install(chunks)
    except AdapterError as error:
        print(f"{error.code}: {error.safe_detail}", file=sys.stderr)
        if error.retry_after_seconds is not None:
            print(f"Retry after at least {error.retry_after_seconds} seconds", file=sys.stderr)
        return 1
    except SnapshotFormatError:
        print("SOURCE_FORMAT_CHANGED: ICIJ bulk archive has an unsupported format", file=sys.stderr)
        return 1
    except OSError, sqlite3.Error:
        print("SOURCE_UNAVAILABLE: could not prepare the local ICIJ snapshot", file=sys.stderr)
        return 1
    print(f"ICIJ {action}: {snapshot.checksum} ({snapshot.byte_size} bytes)")
    return 0
