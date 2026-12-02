"""Prepare and read versioned local snapshots of the official ICIJ bulk archive."""

import asyncio
import csv
import io
import json
import re
import sqlite3
import struct
import sys
from collections.abc import AsyncGenerator, Callable, Generator, Iterable, Iterator
from contextlib import closing
from dataclasses import dataclass
from datetime import UTC, datetime
from hashlib import sha256
from itertools import count
from pathlib import Path
from tempfile import TemporaryDirectory
from time import monotonic, sleep
from typing import TextIO
from unicodedata import category, normalize
from uuid import uuid4
from zipfile import ZIP_DEFLATED, ZIP_STORED, BadZipFile, ZipFile, ZipInfo
from zlib import MAX_WBITS, decompressobj
from zlib import error as ZlibError

from graphx_workers.sources.icij.names import (
    NameForm,
    fuzzy_keys,
    match_methods,
    name_forms,
    partial_forms,
    phonetic_keys,
)

ARCHIVE_URL = "https://offshoreleaks-data.icij.org/offshoreleaks/csv/full-oldb.LATEST.zip"
ARCHIVE_NAME = "full-oldb.zip"
INDEX_NAME = "index.sqlite"
_METADATA_NAME = "snapshot.json"
ARCHIVE_MAX_BYTES = 100 * 1024 * 1024
CSV_NAME = "nodes-officers.csv"
CSV_MAX_BYTES = 96 * 1024 * 1024
_CSV_RECORD_MAX_CHARS = 256 * 1024
_INDEX_MAX_BYTES = 512 * 1024 * 1024
CSV_HEADER = ("node_id", "name", "countries", "country_codes", "sourceID", "valid_until", "note")
CHUNK_BYTES = 256 * 1024
LEGACY_INDEX_VERSION = 2
PATRONYMIC_INDEX_VERSION = 3
PARTIAL_INDEX_VERSION = 4
PHONETIC_INDEX_VERSION = 5
SEARCH_INDEX_VERSION = PHONETIC_INDEX_VERSION
_HASH = re.compile(r"[0-9a-f]{64}")
_GENERATION = re.compile(r"[0-9a-f]{32}")
_NODE_ID = re.compile(r"[0-9]{1,32}")
_EOCD = struct.Struct("<4s4H2IH")
_LOCAL_HEADER = struct.Struct("<4s5H3I2H")
_LOCAL_SIGNATURE = b"PK\x03\x04"
_DATA_DESCRIPTOR = struct.Struct("<3I")
_DESCRIPTOR_SIGNATURE = b"PK\x07\x08"
_HAS_DESCRIPTOR = 1 << 3
_UTF8_FILENAME = 1 << 11


class SnapshotFormatError(ValueError):
    """The archive or local index does not match the supported format."""


class SnapshotUnavailableError(OSError):
    """The required local snapshot is missing, unreadable or outside the byte budget."""


def name_key(value: str) -> str:
    key = " ".join(normalize("NFC", value).casefold().split())
    return key if any(char != " " and category(char) != "Cc" for char in key) else ""


@dataclass(frozen=True, slots=True)
class Officer:
    row_number: int
    normalized_name: str
    fields: dict[str, str]
    search_methods: tuple[str, ...] = ()


@dataclass(frozen=True, slots=True)
class Snapshot:
    directory: Path
    checksum: str
    retrieved_at: datetime
    byte_size: int
    index_sha256: str
    index_version: int

    async def archive_chunks(self) -> AsyncGenerator[bytes]:
        digest = sha256()
        size = 0
        with (self.directory / ARCHIVE_NAME).open("rb") as archive:
            while chunk := archive.read(CHUNK_BYTES):
                size += len(chunk)
                if size > self.byte_size:
                    raise SnapshotFormatError("ICIJ archive does not match its index")
                digest.update(chunk)
                yield chunk
                await asyncio.sleep(0)
        if size != self.byte_size or digest.hexdigest() != self.checksum:
            raise SnapshotFormatError("ICIJ archive does not match its index")

    async def verify_index(self) -> None:
        digest = sha256()
        with (self.directory / INDEX_NAME).open("rb") as index:
            for chunk in _bounded_chunks(index, _INDEX_MAX_BYTES):
                digest.update(chunk)
                await asyncio.sleep(0)
        if digest.hexdigest() != self.index_sha256:
            raise SnapshotFormatError("ICIJ snapshot index failed integrity verification")

    def search(self, normalized_name: str, limit: int) -> Generator[Officer]:
        with closing(_open_index(self.directory)) as db:
            seen: set[str] = set()
            rows = db.execute(
                "SELECT csv_row, node_id, name, countries, country_codes, source_id, valid_until, "
                "note FROM officers INDEXED BY officer_name "
                "WHERE search_name = ? ORDER BY node_id LIMIT ?",
                (normalized_name, limit),
            )
            for row_number, *fields in rows:
                seen.add(fields[0])
                yield Officer(
                    row_number,
                    normalized_name,
                    dict(zip(CSV_HEADER, fields, strict=True)),
                    ("exact",) if self.index_version > LEGACY_INDEX_VERSION else (),
                )
            if self.index_version == LEGACY_INDEX_VERSION or len(seen) >= limit:
                return

            for keys, query, kind, fuzzy in self._variant_passes(normalized_name):
                if kind == _PHONETIC_KEY and seen:
                    return
                with closing(
                    db.execute(_VARIANT_SEARCH_SQL, (json.dumps(list(keys)), kind, limit))
                ) as variants:
                    for row_number, *fields in variants:
                        if fields[0] in seen:
                            continue
                        stored_name = name_key(fields[1])
                        stored_forms = name_forms(
                            stored_name, extended_latin=self.index_version >= PARTIAL_INDEX_VERSION
                        )
                        if not stored_forms:
                            raise SnapshotFormatError("ICIJ search key does not match its row")
                        if kind == _PHONETIC_KEY and query is not None:
                            if not keys.keys() & set(phonetic_keys(stored_forms[0])):
                                raise SnapshotFormatError("ICIJ search key does not match its row")
                            methods = match_methods(
                                query, stored_forms[0], fuzzy=False, phonetic=True
                            )
                        elif query is None:
                            candidate_pairs = partial_forms(stored_forms[0])
                            shared = keys.keys() & candidate_pairs.keys()
                            if not shared:
                                raise SnapshotFormatError("ICIJ search key does not match its row")
                            key = min(shared)
                            methods = match_methods(
                                keys[key], candidate_pairs[key], fuzzy=False, omitted_component=True
                            )
                        else:
                            if len(stored_forms) <= kind:
                                raise SnapshotFormatError("ICIJ search key does not match its row")
                            methods = match_methods(query, stored_forms[kind], fuzzy=fuzzy)
                        seen.add(fields[0])
                        yield Officer(
                            row_number,
                            stored_name,
                            dict(zip(CSV_HEADER, fields, strict=True)),
                            methods,
                        )
                        if len(seen) >= limit:
                            return

    def _variant_passes(
        self, normalized_name: str
    ) -> Generator[tuple[dict[str, NameForm], NameForm | None, int, bool]]:
        extended = self.index_version >= PARTIAL_INDEX_VERSION
        forms = name_forms(normalized_name, extended_latin=extended)
        if not forms:
            return
        full = forms[0]
        passes = [(full, 0)]
        if len(forms) == 2:
            passes.append((forms[1], 0))
        elif len(full.folded) == 2:
            passes.append((full, 1))
        for fuzzy in (False, True):
            for query, kind in passes:
                keys = fuzzy_keys(query) if fuzzy else [query.key]
                if keys:
                    yield dict.fromkeys(keys, query), query, kind, fuzzy
        if extended:
            pairs = partial_forms(full)
            if pairs:
                kind = _PARTIAL_KEY if len(full.folded) == 2 else 0
                yield pairs, None, kind, False
        if self.index_version >= PHONETIC_INDEX_VERSION and (keys := phonetic_keys(full)):
            yield dict.fromkeys(keys, full), full, _PHONETIC_KEY, False


_PARTIAL_KEY = 2
_PHONETIC_KEY = 3
_VARIANT_SEARCH_SQL = """
    SELECT csv_row, officers.node_id, name, countries, country_codes, source_id, valid_until, note
    FROM (
        SELECT DISTINCT lookup.node_id
        FROM json_each(?) AS keys
        CROSS JOIN officer_name_keys AS lookup
        WHERE lookup.search_key = keys.value AND lookup.shortened = ?
        ORDER BY lookup.node_id LIMIT ?
    ) AS matches
    JOIN officers ON officers.node_id = matches.node_id
    ORDER BY officers.node_id
"""


def _index_name_keys(name: str, version: int) -> Generator[tuple[str, int]]:
    extended = version >= PARTIAL_INDEX_VERSION
    forms = name_forms(name, extended_latin=extended)
    for form in forms:
        yield form.key, int(form.without_patronymic)
    if extended and forms and len(forms[0].folded) == 3:
        for key in partial_forms(forms[0]):
            yield key, _PARTIAL_KEY
    if version >= PHONETIC_INDEX_VERSION and forms:
        for key in phonetic_keys(forms[0]):
            yield key, _PHONETIC_KEY


class SnapshotStore:
    def __init__(self, directory: Path, max_bytes: int = ARCHIVE_MAX_BYTES) -> None:
        self.directory = directory
        self.max_bytes = min(max_bytes, ARCHIVE_MAX_BYTES)

    def get(self, checksum: str | None = None, *, index_version: int | None = None) -> Snapshot:
        if checksum is None:
            checksum = _read_pointer(self.directory / "active", 66)
        if _HASH.fullmatch(checksum) is None:
            raise SnapshotFormatError("ICIJ snapshot hash is invalid")
        versions = (
            (index_version,)
            if index_version is not None
            else (
                SEARCH_INDEX_VERSION,
                PARTIAL_INDEX_VERSION,
                PATRONYMIC_INDEX_VERSION,
                LEGACY_INDEX_VERSION,
            )
        )
        for version in versions:
            root = self.directory / f"{checksum}-v{version}"
            try:
                generation = _read_pointer(root / "current", 34)
            except FileNotFoundError:
                continue
            break
        else:
            raise FileNotFoundError("ICIJ snapshot index is unavailable")
        if _GENERATION.fullmatch(generation) is None:
            raise SnapshotFormatError("ICIJ snapshot generation is invalid")
        directory = root / generation
        with (directory / _METADATA_NAME).open("rb") as file:
            content = file.read(513)
        if len(content) > 512:
            raise SnapshotFormatError("ICIJ snapshot metadata exceeds its limit")
        try:
            metadata = json.loads(content)
        except json.JSONDecodeError as error:
            raise SnapshotFormatError("ICIJ snapshot metadata is invalid") from error
        if not isinstance(metadata, dict) or metadata.get("sha256") != checksum:
            raise SnapshotFormatError("ICIJ snapshot metadata is invalid")
        size = metadata.get("byte_size")
        index_digest = metadata.get("index_sha256")
        if (
            type(size) is not int
            or not isinstance(index_digest, str)
            or _HASH.fullmatch(index_digest) is None
        ):
            raise SnapshotFormatError("ICIJ snapshot metadata is invalid")
        if not 0 < size <= self.max_bytes:
            raise SnapshotUnavailableError("ICIJ snapshot exceeds the configured artifact budget")
        try:
            retrieved_at = datetime.fromisoformat(metadata["retrieved_at"])
        except (KeyError, TypeError, ValueError) as error:
            raise SnapshotFormatError("ICIJ index timestamp is invalid") from error
        if retrieved_at.utcoffset() is None:
            raise SnapshotFormatError("ICIJ index timestamp has no timezone")
        return Snapshot(directory, checksum, retrieved_at, size, index_digest, version)

    def install(
        self,
        chunks: Iterable[bytes],
        retrieved_at: datetime | None = None,
        *,
        expected_checksum: str | None = None,
        activate: bool = True,
    ) -> Snapshot:
        """Stage original bytes, build the index, then atomically select the pair."""
        self.directory.mkdir(parents=True, exist_ok=True)
        with TemporaryDirectory(prefix=".refresh-", dir=self.directory) as staging:
            work = Path(staging)
            pair = work / "snapshot"
            pair.mkdir()
            archive = pair / ARCHIVE_NAME
            size, checksum = _save_archive(archive, chunks, self.max_bytes)
            if expected_checksum is not None and checksum != expected_checksum:
                raise SnapshotFormatError("ICIJ archive does not match its snapshot checksum")
            timestamp = retrieved_at or datetime.now(UTC)
            if timestamp.utcoffset() is None:
                raise ValueError("ICIJ retrieval timestamp must include a timezone")
            _build_index(pair)
            with (pair / INDEX_NAME).open("rb") as index:
                index_digest = _digest_file(index, _INDEX_MAX_BYTES)
            (pair / _METADATA_NAME).write_text(
                json.dumps(
                    {
                        "sha256": checksum,
                        "byte_size": size,
                        "retrieved_at": timestamp.isoformat(),
                        "index_sha256": index_digest,
                    }
                ),
                encoding="ascii",
            )
            if not self._verified_existing_pair(checksum, size):
                root = self.directory / f"{checksum}-v{SEARCH_INDEX_VERSION}"
                root.mkdir(exist_ok=True)
                generation = uuid4().hex
                pair.rename(root / generation)
                pointer = work / "current"
                pointer.write_text(generation + "\n", encoding="ascii")
                _replace_pointer(pointer, root / "current")
            snapshot = self.get(checksum, index_version=SEARCH_INDEX_VERSION)
            if snapshot.byte_size != size:
                raise SnapshotFormatError("ICIJ index size does not match its archive")
            if activate:
                pointer = work / "active"
                pointer.write_text(checksum + "\n", encoding="ascii")
                _replace_pointer(pointer, self.directory / "active")
            return snapshot

    def reindex_active(self) -> Snapshot:
        snapshot = self.get()
        with (snapshot.directory / ARCHIVE_NAME).open("rb") as archive:
            return self.install(
                _bounded_chunks(archive, snapshot.byte_size),
                snapshot.retrieved_at,
                expected_checksum=snapshot.checksum,
                activate=False,
            )

    def _verified_existing_pair(self, checksum: str, size: int) -> bool:
        try:
            snapshot = self.get(checksum, index_version=SEARCH_INDEX_VERSION)
            if snapshot.byte_size != size:
                return False
            with (snapshot.directory / ARCHIVE_NAME).open("rb") as archive:
                if _digest_file(archive, size) != checksum:
                    return False
            with (snapshot.directory / INDEX_NAME).open("rb") as index:
                return _digest_file(index, _INDEX_MAX_BYTES) == snapshot.index_sha256
        except OSError, SnapshotFormatError, UnicodeError:
            return False


def _read_pointer(path: Path, read_limit: int) -> str:
    def read() -> str:
        with path.open("r", encoding="ascii") as pointer:
            return pointer.read(read_limit).removesuffix("\n")

    return _retry_pointer_operation(read)


def _replace_pointer(source: Path, target: Path) -> None:
    _retry_pointer_operation(lambda: source.replace(target))


def _retry_pointer_operation[T](operation: Callable[[], T]) -> T:
    deadline = monotonic() + 1
    while True:
        try:
            return operation()
        except PermissionError as error:
            # Windows can deny both reads and replacements during a concurrent pointer update.
            winerror = getattr(error, "winerror", None)
            windows_denial = winerror in (5, 32) or (sys.platform == "win32" and winerror is None)
            if not windows_denial or monotonic() >= deadline:
                raise
            sleep(0.02)


def _bounded_chunks(stream: io.BufferedReader, size_limit: int) -> Iterator[bytes]:
    size = 0
    while chunk := stream.read(CHUNK_BYTES):
        size += len(chunk)
        if size > size_limit:
            raise SnapshotFormatError("ICIJ snapshot file exceeds its byte limit")
        yield chunk


def _digest_file(stream: io.BufferedReader, size_limit: int) -> str:
    digest = sha256()
    for chunk in _bounded_chunks(stream, size_limit):
        digest.update(chunk)
    return digest.hexdigest()


def _save_archive(path: Path, chunks: Iterable[bytes], max_bytes: int) -> tuple[int, str]:
    size = 0
    digest = sha256()
    with path.open("wb") as archive:
        for chunk in chunks:
            size += len(chunk)
            if size > max_bytes:
                raise SnapshotFormatError("ICIJ archive exceeds the configured byte limit")
            digest.update(chunk)
            archive.write(chunk)
    return size, digest.hexdigest()


def _check_zip_directory(path: Path) -> tuple[int, int]:
    with path.open("rb") as archive:
        size = archive.seek(0, io.SEEK_END)
        archive.seek(max(0, size - _EOCD.size - 65_535 - 20))
        tail = archive.read()
    offset = tail.rfind(b"PK\x05\x06")
    if offset < 0 or len(tail) - offset < _EOCD.size:
        raise SnapshotFormatError("ICIJ archive lacks a supported ZIP directory")
    _, disk, directory_disk, local, total, length, start, comment = _EOCD.unpack_from(tail, offset)
    if (
        disk != 0
        or directory_disk != 0
        or local != total
        or total > 128
        or length > 64 * 1024
        or start + length != size - len(tail) + offset
        or _EOCD.size + comment != len(tail) - offset
        or (offset >= 20 and tail[offset - 20 : offset - 16] == b"PK\x06\x07")
    ):
        raise SnapshotFormatError("ICIJ archive lacks a supported ZIP directory")
    return int(total), int(start)


def _build_index(directory: Path) -> None:
    archive = directory / ARCHIVE_NAME
    entries, directory_start = _check_zip_directory(archive)
    try:
        with ZipFile(archive) as zipped, closing(sqlite3.connect(directory / INDEX_NAME)) as db:
            all_members = zipped.infolist()
            if len(all_members) != entries:
                raise SnapshotFormatError("ICIJ archive directory has an invalid entry count")
            members = [item for item in all_members if item.filename == CSV_NAME]
            if (
                len(members) != 1
                or not 0 < members[0].file_size <= CSV_MAX_BYTES
                or members[0].compress_type not in (ZIP_DEFLATED, ZIP_STORED)
            ):
                raise SnapshotFormatError("ICIJ archive lacks a supported officers CSV")
            officers = members[0]
            _validate_zip_layout(archive, all_members, directory_start, officers)
            with (
                zipped.open(officers) as member,
                io.TextIOWrapper(member, encoding="utf-8-sig", newline="") as csv_file,
                db,
            ):
                db.execute("PRAGMA page_size = 4096")
                db.execute(f"PRAGMA max_page_count = {_INDEX_MAX_BYTES // 4096}")
                db.execute(
                    "CREATE TABLE officers (node_id TEXT PRIMARY KEY, search_name TEXT NOT NULL, "
                    "csv_row INTEGER NOT NULL, name TEXT NOT NULL, countries TEXT NOT NULL, "
                    "country_codes TEXT NOT NULL, source_id TEXT NOT NULL, "
                    "valid_until TEXT NOT NULL, note TEXT NOT NULL)"
                )
                db.executemany("INSERT INTO officers VALUES (?,?,?,?,?,?,?,?,?)", _rows(csv_file))
                db.execute("CREATE INDEX officer_name ON officers (search_name, node_id)")
                db.execute(
                    "CREATE TABLE officer_name_keys (search_key TEXT NOT NULL, "
                    "shortened INTEGER NOT NULL, node_id TEXT NOT NULL, "
                    "PRIMARY KEY (search_key, shortened, node_id)) WITHOUT ROWID"
                )
                db.executemany(
                    "INSERT INTO officer_name_keys VALUES (?,?,?)",
                    (
                        (key, kind, node_id)
                        for node_id, name in db.execute("SELECT node_id, search_name FROM officers")
                        for key, kind in _index_name_keys(name, SEARCH_INDEX_VERSION)
                    ),
                )
    except (
        BadZipFile,
        UnicodeError,
        csv.Error,
        sqlite3.IntegrityError,
        NotImplementedError,
        RuntimeError,
        ZlibError,
    ) as error:
        raise SnapshotFormatError(
            "ICIJ archive or officers CSV has an unsupported format"
        ) from error


def _validate_zip_layout(
    archive: Path, members: list[ZipInfo], directory_start: int, officers: ZipInfo
) -> None:
    ordered = sorted(members, key=lambda member: member.header_offset)
    boundaries = [member.header_offset for member in ordered[1:]] + [directory_start]
    with archive.open("rb") as stream:
        for member, boundary in zip(ordered, boundaries, strict=True):
            if not 0 <= member.header_offset < boundary <= directory_start:
                raise SnapshotFormatError("ICIJ archive has an invalid local ZIP header offset")
            data_start = _validate_member_layout(stream, member, boundary)
            if member is officers:
                _validate_officers_stream(stream, officers, data_start)


def _validate_member_layout(stream: io.BufferedReader, member: ZipInfo, next_boundary: int) -> int:
    stream.seek(member.header_offset)
    header = stream.read(_LOCAL_HEADER.size)
    if len(header) != _LOCAL_HEADER.size or not header.startswith(_LOCAL_SIGNATURE):
        raise SnapshotFormatError("ICIJ archive has an invalid local ZIP header")
    _, _, flags, method, _, _, crc, compressed, size, name_len, extra_len = _LOCAL_HEADER.unpack(
        header
    )
    local_values = (crc, compressed, size)
    directory_values = (member.CRC, member.compress_size, member.file_size)
    data_start = stream.tell() + name_len + extra_len
    data_end = data_start + member.compress_size
    if data_end > next_boundary or data_start > data_end:
        raise SnapshotFormatError("ICIJ archive has overlapping ZIP structures")
    encoding = "utf-8" if flags & _UTF8_FILENAME else "cp437"
    if (
        flags != member.flag_bits
        or method != member.compress_type
        or stream.read(name_len).decode(encoding) != member.orig_filename
    ):
        raise SnapshotFormatError("ICIJ archive ZIP headers disagree")

    if flags & _HAS_DESCRIPTOR:
        for local, central in zip(local_values, directory_values, strict=True):
            if local not in (0, central):
                raise SnapshotFormatError("ICIJ archive ZIP headers disagree")
        _validate_descriptor(stream, data_end, next_boundary, directory_values)
    elif local_values != directory_values:
        raise SnapshotFormatError("ICIJ archive ZIP headers disagree")
    elif data_end != next_boundary:
        raise SnapshotFormatError("ICIJ archive member does not end at the next ZIP structure")
    return int(data_start)


def _validate_officers_stream(stream: io.BufferedReader, member: ZipInfo, data_start: int) -> None:
    if member.compress_type == ZIP_STORED:
        if member.compress_size != member.file_size:
            raise SnapshotFormatError("ICIJ officers CSV size does not match the ZIP directory")
        return

    stream.seek(data_start)
    size = 0
    for chunk in _inflate_member(stream, member.compress_size):
        size += len(chunk)
        if size > member.file_size:
            raise SnapshotFormatError("ICIJ officers CSV size does not match the ZIP directory")
    if size != member.file_size:
        raise SnapshotFormatError("ICIJ officers CSV size does not match the ZIP directory")


def _validate_descriptor(
    stream: io.BufferedReader,
    data_end: int,
    next_boundary: int,
    directory_values: tuple[int, int, int],
) -> None:
    unsigned_size = _DATA_DESCRIPTOR.size
    signed_size = unsigned_size + len(_DESCRIPTOR_SIGNATURE)
    descriptor_size = next_boundary - data_end
    if descriptor_size not in (unsigned_size, signed_size):
        raise SnapshotFormatError("ICIJ archive ZIP descriptor has an invalid size")
    stream.seek(data_end)
    descriptor = stream.read(descriptor_size)
    if descriptor_size == signed_size and descriptor.startswith(_DESCRIPTOR_SIGNATURE):
        descriptor = descriptor[len(_DESCRIPTOR_SIGNATURE) :]
    if len(descriptor) != unsigned_size or _DATA_DESCRIPTOR.unpack(descriptor) != directory_values:
        raise SnapshotFormatError("ICIJ archive ZIP descriptor disagrees with the directory")


def _inflate_member(stream: io.BufferedReader, compressed_bytes: int) -> Iterator[bytes]:
    decoder = decompressobj(-MAX_WBITS)
    while compressed_bytes:
        compressed = stream.read(min(CHUNK_BYTES, compressed_bytes))
        if not compressed:
            raise SnapshotFormatError("ICIJ officers CSV compressed stream ended early")
        compressed_bytes -= len(compressed)
        while compressed:
            yield decoder.decompress(compressed, CHUNK_BYTES)
            if decoder.unused_data:
                raise SnapshotFormatError("ICIJ officers CSV has trailing compressed data")
            compressed = decoder.unconsumed_tail
    while chunk := decoder.decompress(b"", CHUNK_BYTES):
        yield chunk
    if not decoder.eof:
        raise SnapshotFormatError("ICIJ officers CSV compressed stream ended early")


def _rows(lines: TextIO) -> Iterator[tuple[str | int, ...]]:
    remaining = _CSV_RECORD_MAX_CHARS

    def bounded_lines() -> Iterator[str]:
        nonlocal remaining
        while line := lines.readline(remaining + 1):
            remaining -= len(line)
            if remaining < 0:
                raise SnapshotFormatError("ICIJ officers CSV record exceeds its character limit")
            yield line

    rows = csv.reader(bounded_lines(), strict=True)
    if tuple(next(rows, ())) != CSV_HEADER:
        raise SnapshotFormatError("ICIJ officers CSV header has changed")
    for row_number in count(2):
        remaining = _CSV_RECORD_MAX_CHARS
        row = next(rows, None)
        if row is None:
            return
        if (
            len(row) != len(CSV_HEADER)
            or not _NODE_ID.fullmatch(row[0])
            or any("\x00" in field for field in row)
        ):
            raise SnapshotFormatError("ICIJ officers CSV row has an unsupported format")
        yield row[0], name_key(row[1]), row_number, *row[1:]


def _open_index(directory: Path) -> sqlite3.Connection:
    index = directory / INDEX_NAME
    if not index.is_file():
        raise SnapshotUnavailableError("ICIJ snapshot index is unavailable")
    return sqlite3.connect(f"{index.resolve().as_uri()}?mode=ro&immutable=1", uri=True)
