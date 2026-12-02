import asyncio
import io
import sqlite3
import struct
import sys
from collections.abc import Iterator
from contextlib import closing
from datetime import UTC, datetime, timedelta
from email.message import Message
from hashlib import sha256
from pathlib import Path
from threading import Barrier, Event
from typing import Any, cast
from urllib.error import HTTPError, URLError
from zipfile import ZIP_DEFLATED, ZIP_STORED, ZipFile, ZipInfo
from zlib import crc32

import pytest
from test_fixture_adapter import RecordingContext as FixtureRecordingContext

from graphx_workers.contracts.messages import CollectLimits, SourceQuery
from graphx_workers.entrypoints import icij_refresh
from graphx_workers.sdk import (
    AdapterContext,
    AdapterError,
    CollectRequest,
    ErrorCode,
    PermanentAdapterError,
    RateLimitedError,
    TransientAdapterError,
)
from graphx_workers.sources.icij import snapshot as snapshot_module
from graphx_workers.sources.icij.adapter import (
    PARTIAL_RAW_REF,
    PATRONYMIC_RAW_REF,
    RAW_REF,
    SEARCH_RAW_REF,
    ICIJAdapter,
)
from graphx_workers.sources.icij.names import NAME_SEARCH_VERSION
from graphx_workers.sources.icij.snapshot import (
    ARCHIVE_NAME,
    ARCHIVE_URL,
    CSV_NAME,
    INDEX_NAME,
    LEGACY_INDEX_VERSION,
    PARTIAL_INDEX_VERSION,
    PATRONYMIC_INDEX_VERSION,
    SEARCH_INDEX_VERSION,
    SnapshotFormatError,
    SnapshotStore,
)

FIXTURES = Path(__file__).parent / "fixtures" / "icij"
NOW = datetime(2026, 11, 30, 12, tzinfo=UTC)


class RecordingContext(FixtureRecordingContext):
    deadline = datetime.max.replace(tzinfo=UTC)


def archive_for(content: bytes) -> bytes:
    buffer = io.BytesIO()
    with ZipFile(buffer, "w") as archive:
        archive.writestr(ZipInfo(CSV_NAME), content)
    return buffer.getvalue()


def named_archive(*rows: tuple[str, str]) -> bytes:
    header = (FIXTURES / CSV_NAME).read_bytes().splitlines()[0]
    return archive_for(
        header + b"\n" + "".join(f"{key},{name},,,,,\n" for key, name in rows).encode()
    )


def collect_request(
    name: str = "  E\u0301LIA\tGraphx-fixture ", *, max_records: int = 10, max_bytes: int = 4096
) -> CollectRequest:
    return CollectRequest(
        operation="search_subject",
        purpose="subject_discovery",
        query=SourceQuery(type="person", name=name),
        limits=CollectLimits(max_records=max_records, max_bytes=max_bytes, timeout_seconds=30),
        deadline=NOW,
    )


@pytest.mark.asyncio
async def test_officer_lookup_preserves_original_and_logical_csv_rows(tmp_path: Path) -> None:
    csv = (FIXTURES / CSV_NAME).read_bytes().replace(b"Synthetic note,", b"Synthetic note,\n")
    header, first, second = csv.split(b"\n", maxsplit=2)
    # Reverse the order in the archive to check sort order independently of locators.
    content = archive_for(header + b"\n" + second.rstrip(b"\r\n") + b"\n" + first + b"\n")
    store = SnapshotStore(tmp_path)
    store.install([content], NOW)
    adapter = ICIJAdapter(store)
    context = RecordingContext()
    result = await adapter.collect(collect_request(), cast(AdapterContext, context))

    (artifact,) = result.artifacts
    assert context.saved_content == [content]
    assert artifact.sha256 == sha256(content).hexdigest()
    assert artifact.retrieved_at == NOW and str(artifact.source_uri) == ARCHIVE_URL
    assert [record.external_id for record in result.records] == ["99000001", "99000002"]
    assert [claim.evidence_locator for claim in result.claims] == [
        {"csv_file": CSV_NAME, "csv_row": 3},
        {"csv_file": CSV_NAME, "csv_row": 2},
    ]
    for record, claim in zip(result.records, result.claims, strict=True):
        assert record.record_type == "Officer" and record.artifact_local_ref == artifact.local_ref
        assert claim.subject_local_ref == record.local_ref
        assert claim.normalized_value == "élia graphx-fixture"
        assert claim.qualifiers["icij_name_search"] == {
            "version": NAME_SEARCH_VERSION,
            "methods": ["exact"],
        }
        assert claim.valid_to is None and claim.temporal_basis == "unknown"
    assert result.records[1].raw_data["valid_until"] == "Synthetic coverage through 2015"
    assert result.records[1].raw_data["note"] == "Synthetic note,\n with comma"
    limited = await adapter.collect(collect_request(max_records=1), cast(AdapterContext, context))
    assert [record.external_id for record in limited.records] == ["99000001"]
    with pytest.raises(AdapterError) as too_small:
        await adapter.collect(collect_request(max_bytes=100), cast(AdapterContext, context))
    assert too_small.value.code is ErrorCode.CONTRACT_VALIDATION_FAILED


@pytest.mark.asyncio
async def test_search_ranks_variants_and_preserves_source_names(tmp_path: Path) -> None:
    archive = named_archive(
        ("90", "ALEXANDR VELINOV"),
        ("91", "ALEXANDR VELINOV"),
        ("10", "Velinov Alexandr"),
        ("20", "Alexandr Velinova"),
        ("30", "Alexandr Veldinova"),
    )
    store = SnapshotStore(tmp_path)
    store.install([archive], NOW)
    adapter = ICIJAdapter(store)

    exact = await adapter.collect(
        collect_request("Alexandr Velinov", max_records=4), cast(AdapterContext, RecordingContext())
    )
    assert [record.external_id for record in exact.records] == ["90", "91", "10", "20"]
    assert [claim.qualifiers["icij_name_search"]["methods"] for claim in exact.claims] == [
        ["exact"],
        ["exact"],
        ["component_order"],
        ["one_edit"],
    ]

    for query, methods in (
        (
            "Вэлинов Александр Яковлевич",
            {"transliteration", "component_order", "without_patronymic"},
        ),
        ("Александр Вэлинов", {"transliteration"}),
        ("Velinov Alexandr", {"component_order"}),
        ("Aleksandr Velinov", {"spelling_variant"}),
        ("Alexandr Velnov", {"one_edit"}),
        ("Alexandr Vleinov", {"one_edit"}),
    ):
        result = await adapter.collect(
            collect_request(query), cast(AdapterContext, RecordingContext())
        )
        claims = {
            record.external_id: claim
            for record, claim in zip(result.records, result.claims, strict=True)
        }
        assert {"90", "91", "10"} <= claims.keys(), query
        claim = claims["90"]
        assert claim.raw_value == "ALEXANDR VELINOV"
        assert claim.normalized_value == "alexandr velinov"
        assert claim.evidence_locator == {"csv_file": CSV_NAME, "csv_row": 2}
        assert set(claim.qualifiers["icij_name_search"]["methods"]) == methods
        assert "30" not in claims

    not_found = await adapter.collect(
        collect_request("Alxandr Velnov"), cast(AdapterContext, RecordingContext())
    )
    assert not_found.outcome == "not_found"


def test_partial_lookup_ranks_recognized_patronymics_first(tmp_path: Path) -> None:
    snapshot = SnapshotStore(tmp_path).install(
        [named_archive(("2", "Alexandr Velinov Yakovlevich"), ("1", "Alexandr Velinov James"))],
        NOW,
    )
    preferred, partial = snapshot.search("alexandr velinov", 10)
    assert preferred.fields["node_id"] == "2"
    assert preferred.search_methods == ("without_patronymic",)
    assert partial.fields["node_id"] == "1"
    assert partial.search_methods == ("omitted_component",)


def test_partial_lookup_requires_two_matching_components(tmp_path: Path) -> None:
    snapshot = SnapshotStore(tmp_path).install(
        [
            named_archive(
                ("1", "Sævar Miló Þórsdoð"),
                ("2", "Sævar Jasmin Þórsdoð"),
                ("3", "Þórsdoð Sævar"),
            )
        ],
        NOW,
    )
    for query in ("saevar milo", "miló sævar", "milo thorsdod"):
        (match,) = snapshot.search(query, 10)
        assert match.fields["node_id"] == "1"
        assert "omitted_component" in match.search_methods
    full, partial = snapshot.search("Sævar Miló Þórsdoð".casefold(), 10)
    assert full.fields["node_id"] == "1"
    assert partial.fields["node_id"] == "3"
    assert partial.search_methods == ("component_order", "omitted_component")
    for query in ("thorsdod", "mila thorsdod", "al saevar", "saevar saevar"):
        assert not list(snapshot.search(query, 10))


def test_phonetic_lookup_requires_full_signature_and_an_anchor(tmp_path: Path) -> None:
    snapshot = SnapshotStore(tmp_path).install(
        [
            named_archive(
                ("1", "Mira Laurdon Surov"),
                ("2", "Mira Lardun Surav"),
                ("3", "Petra Baudrin"),
                ("4", "Petra Boydrin"),
            )
        ],
        NOW,
    )
    (match,) = snapshot.search("лёйрдон мира сюрёв", 10)
    assert match.fields["node_id"] == "1"
    assert match.search_methods == ("transliteration", "component_order", "phonetic_variant")
    for query in ("мйира лёйрдон сюрёв", "мира лёйрдон", "мира лёйрдон сурович", "мира"):
        assert not list(snapshot.search(query, 10))
    (exact,) = snapshot.search("petra boydrin", 10)
    assert exact.fields["node_id"] == "4"
    assert exact.search_methods == ("exact",)


@pytest.mark.asyncio
async def test_phonetic_lookup_preserves_in_progress_partial_index(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    store = SnapshotStore(tmp_path)
    with monkeypatch.context() as legacy:
        legacy.setattr(snapshot_module, "SEARCH_INDEX_VERSION", PARTIAL_INDEX_VERSION)
        store.install([named_archive(("1", "Mira Laurdon Surov"))], NOW)
    adapter = ICIJAdapter(store)
    context = RecordingContext()
    request = collect_request("Мира Лёйрдон Сюрёв")
    previous = await adapter.collect(request, cast(AdapterContext, context))
    assert previous.artifacts[0].local_ref == PARTIAL_RAW_REF
    assert previous.outcome == "not_found"

    store.reindex_active()
    assert await adapter.collect(request, cast(AdapterContext, context)) == previous
    fresh = await adapter.collect(request, cast(AdapterContext, RecordingContext()))
    assert [record.external_id for record in fresh.records] == ["1"]
    assert fresh.claims[0].qualifiers["icij_name_search"]["methods"] == [
        "transliteration",
        "phonetic_variant",
    ]


@pytest.mark.asyncio
async def test_reindex_preserves_an_in_progress_legacy_lookup(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    store = SnapshotStore(tmp_path)
    archive = named_archive(("1", "Alexandr Velinov"), ("2", "Velinov Alexandr"))
    with monkeypatch.context() as legacy:
        legacy.setattr(snapshot_module, "SEARCH_INDEX_VERSION", LEGACY_INDEX_VERSION)
        old = store.install([archive], NOW)
    context = RecordingContext()
    request = collect_request("Alexandr Velinov")
    adapter = ICIJAdapter(store)
    legacy_result = await adapter.collect(request, cast(AdapterContext, context))
    assert [record.external_id for record in legacy_result.records] == ["1"]
    assert legacy_result.claims[0].qualifiers == {}
    assert legacy_result.artifacts[0].local_ref == RAW_REF

    new = store.reindex_active()
    assert new.checksum == old.checksum and new.retrieved_at == old.retrieved_at
    assert new.index_version == SEARCH_INDEX_VERSION
    assert await adapter.collect(request, cast(AdapterContext, context)) == legacy_result
    fresh = await adapter.collect(request, cast(AdapterContext, RecordingContext()))
    assert [record.external_id for record in fresh.records] == ["1", "2"]
    assert fresh.artifacts[0].local_ref == SEARCH_RAW_REF


def test_reindex_does_not_replace_a_newly_activated_snapshot(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    store = SnapshotStore(tmp_path)
    original = store.install([named_archive(("1", "Alexandr Velinov"))], NOW)
    build = snapshot_module._build_index
    refreshed = False

    def build_and_refresh(directory: Path) -> None:
        nonlocal refreshed
        build(directory)
        if not refreshed:
            refreshed = True
            store.install([named_archive(("2", "Mira Roven"))], NOW + timedelta(seconds=1))

    monkeypatch.setattr(snapshot_module, "_build_index", build_and_refresh)
    assert store.reindex_active().checksum == original.checksum
    active = store.get()
    assert active.checksum != original.checksum
    assert active.retrieved_at == NOW + timedelta(seconds=1)


@pytest.mark.asyncio
async def test_partial_lookup_preserves_in_progress_patronymic_index(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    store = SnapshotStore(tmp_path)
    with monkeypatch.context() as legacy:
        legacy.setattr(snapshot_module, "SEARCH_INDEX_VERSION", PATRONYMIC_INDEX_VERSION)
        store.install([named_archive(("1", "Roven Mira"), ("2", "Mira Rose Roven"))], NOW)
    adapter = ICIJAdapter(store)
    context = RecordingContext()
    request = collect_request("Mira Roven")
    previous = await adapter.collect(request, cast(AdapterContext, context))
    assert previous.artifacts[0].local_ref == PATRONYMIC_RAW_REF
    assert [record.external_id for record in previous.records] == ["1"]
    assert previous.claims[0].qualifiers["icij_name_search"]["version"] == "icij-name-search/1.0.0"

    store.reindex_active()
    assert await adapter.collect(request, cast(AdapterContext, context)) == previous
    fresh = await adapter.collect(request, cast(AdapterContext, RecordingContext()))
    assert [record.external_id for record in fresh.records] == ["1", "2"]
    assert fresh.claims[1].qualifiers["icij_name_search"]["methods"] == ["omitted_component"]


@pytest.mark.asyncio
async def test_snapshot_selection_survives_refresh_between_deliveries(tmp_path: Path) -> None:
    store = SnapshotStore(tmp_path)
    csv = (FIXTURES / CSV_NAME).read_bytes()
    original = archive_for(csv)
    first_snapshot = store.install([original], NOW)
    adapter = ICIJAdapter(store)
    replay = RecordingContext()
    request = collect_request()
    first = await adapter.collect(request, cast(AdapterContext, replay))

    new = archive_for(csv.replace("Élia".encode(), b"Other"))
    store.install([new], NOW)
    assert await adapter.collect(request, cast(AdapterContext, replay)) == first
    assert replay.saved_content == [original]

    fresh = RecordingContext(attempt_no=2)
    second = await adapter.collect(request, cast(AdapterContext, fresh))
    assert second.outcome == "not_found" and not second.records and not second.claims
    assert fresh.saved_content == [new]

    (first_snapshot.directory / INDEX_NAME).unlink()
    with pytest.raises(TransientAdapterError) as missing:
        await adapter.collect(request, cast(AdapterContext, replay))
    assert missing.value.code is ErrorCode.SOURCE_UNAVAILABLE
    assert replay.saved_content == [original]


@pytest.mark.asyncio
async def test_corrupt_local_zip_is_rejected_before_object_registration(tmp_path: Path) -> None:
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    snapshot = store.install([content], NOW)
    (snapshot.directory / ARCHIVE_NAME).write_bytes(b"corrupt")
    context = RecordingContext()
    with pytest.raises(PermanentAdapterError) as invalid:
        await ICIJAdapter(store).collect(collect_request(), cast(AdapterContext, context))
    assert invalid.value.code is ErrorCode.SOURCE_FORMAT_CHANGED
    assert context.saved_artifacts == []


@pytest.mark.asyncio
@pytest.mark.parametrize("unreadable", [False, True])
async def test_index_format_failure_keeps_the_already_saved_zip(
    tmp_path: Path, unreadable: bool
) -> None:
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    snapshot = store.install([content], NOW)
    index = snapshot.directory / INDEX_NAME
    if unreadable:
        index.write_bytes(b"not a SQLite database")
    else:
        with closing(sqlite3.connect(index)) as db, db:
            db.execute("UPDATE officers SET csv_row = 99 WHERE node_id = '99000001'")
    context = RecordingContext()
    with pytest.raises(PermanentAdapterError) as invalid:
        await ICIJAdapter(store).collect(collect_request(), cast(AdapterContext, context))
    assert invalid.value.code is ErrorCode.SOURCE_FORMAT_CHANGED
    assert context.saved_content == [content]
    assert len(context.saved_artifacts) == 1


def test_failed_refresh_preserves_active_snapshot(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    original = store.install([content], NOW)
    malformed = archive_for((FIXTURES / "malformed-officers.csv").read_bytes())
    for broken in (b"not zip", malformed):
        with pytest.raises(SnapshotFormatError):
            store.install([broken], NOW)
        assert store.get() == original
    with pytest.raises(SnapshotFormatError, match="byte limit"):
        SnapshotStore(tmp_path, len(content) - 1).install([content], NOW)
    monkeypatch.setattr("graphx_workers.sources.icij.snapshot.CSV_MAX_BYTES", 10)
    with pytest.raises(SnapshotFormatError, match="officers CSV"):
        store.install([content], NOW)
    assert store.get() == original


def test_ensure_downloads_once(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    archive = named_archive(("1", "Mira Roven"))
    downloads: list[int] = []

    def download(max_bytes: int) -> Iterator[bytes]:
        downloads.append(max_bytes)
        yield archive

    monkeypatch.setenv("ICIJ_SNAPSHOT_DIRECTORY", str(tmp_path))
    monkeypatch.setattr(sys, "argv", ["graphx-icij-refresh", "--ensure"])
    monkeypatch.setattr(icij_refresh, "_download", download)

    assert icij_refresh.main() == 0
    ready = SnapshotStore(tmp_path).get()
    assert ready.index_version == SEARCH_INDEX_VERSION
    assert icij_refresh.main() == 0
    assert len(downloads) == 1
    assert SnapshotStore(tmp_path).get() == ready


def test_refresh_repairs_existing_copy_of_same_hash(tmp_path: Path) -> None:
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    snapshot = store.install([content], NOW)
    (snapshot.directory / ARCHIVE_NAME).unlink()
    (snapshot.directory / INDEX_NAME).write_bytes(b"damaged index")

    refreshed = store.install([content], NOW)

    assert store.get() == refreshed
    assert refreshed.checksum == snapshot.checksum and refreshed.directory != snapshot.directory
    assert (refreshed.directory / ARCHIVE_NAME).read_bytes() == content
    assert len(list(refreshed.search("élia graphx-fixture", 10))) == 2


@pytest.mark.asyncio
async def test_concurrent_repairs_publish_only_complete_generations(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    damaged = store.install([content], NOW)
    (damaged.directory / INDEX_NAME).write_bytes(b"damaged index")
    barrier = Barrier(2, timeout=5)
    check_existing = store._verified_existing_pair

    def check_with_barrier(checksum: str, size: int) -> bool:
        verified = check_existing(checksum, size)
        barrier.wait()
        return verified

    monkeypatch.setattr(store, "_verified_existing_pair", check_with_barrier)
    snapshots = await asyncio.gather(
        asyncio.to_thread(store.install, [content], NOW),
        asyncio.to_thread(store.install, [content], NOW + timedelta(seconds=1)),
    )
    active = store.get()
    for snapshot in [active, *snapshots]:
        assert snapshot.checksum == damaged.checksum
        assert snapshot.directory != damaged.directory
        await snapshot.verify_index()


def test_refresh_retries_windows_pointer_sharing_errors(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    original_replace = Path.replace
    denied: set[str] = set()

    class ShareDenied(PermissionError):
        winerror = 5

    def replace(source: Path, target: Path) -> Path:
        if target.name in {"active", "current"} and target.name not in denied:
            denied.add(target.name)
            raise ShareDenied("reader still holds the pointer")
        return original_replace(source, target)

    monkeypatch.setattr(Path, "replace", replace)
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    assert store.install([content], NOW) == store.get()
    assert denied == {"active", "current"}


def test_snapshot_lookup_retries_windows_pointer_sharing_errors(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    active = store.install([content], NOW)
    original_open = Path.open
    denied: set[str] = set()

    class ShareDenied(PermissionError):
        winerror = 32

    def open_pointer(path: Path, *args: Any, **kwargs: Any) -> Any:
        if path.name in {"active", "current"} and path.name not in denied:
            denied.add(path.name)
            raise ShareDenied("replace holds the pointer")
        return original_open(path, *args, **kwargs)

    monkeypatch.setattr(Path, "open", open_pointer)
    assert store.get() == active
    assert denied == {"active", "current"}


def test_rejects_wide_csv_before_materializing_all_fields(tmp_path: Path) -> None:
    header = (FIXTURES / CSV_NAME).read_bytes().splitlines()[0]
    content = archive_for(header + b"\n1," + b"," * (300 * 1024) + b"\n")
    with pytest.raises(SnapshotFormatError, match="record exceeds"):
        SnapshotStore(tmp_path).install([content], NOW)


@pytest.mark.asyncio
async def test_no_match_after_deadline_is_a_timeout(tmp_path: Path) -> None:
    store = SnapshotStore(tmp_path)
    content = archive_for((FIXTURES / CSV_NAME).read_bytes())
    store.install([content], NOW)
    context = RecordingContext()
    context.deadline = datetime.min.replace(tzinfo=UTC)
    with pytest.raises(TransientAdapterError) as failure:
        await ICIJAdapter(store).collect(collect_request("Absent"), cast(AdapterContext, context))
    assert failure.value.code is ErrorCode.SOURCE_TIMEOUT
    assert context.saved_content == [content]


@pytest.mark.asyncio
async def test_control_only_name_is_unsupported(tmp_path: Path) -> None:
    context = RecordingContext()
    with pytest.raises(PermanentAdapterError) as failure:
        await ICIJAdapter(SnapshotStore(tmp_path)).collect(
            collect_request("\x01"), cast(AdapterContext, context)
        )
    assert failure.value.code is ErrorCode.SOURCE_UNSUPPORTED_OPERATION
    assert context.saved_artifacts == []


def test_rejects_incorrect_zip_directory_count(tmp_path: Path) -> None:
    buffer = io.BytesIO()
    with ZipFile(buffer, "w") as archive:
        archive.writestr(ZipInfo(CSV_NAME), (FIXTURES / CSV_NAME).read_bytes())
        archive.writestr(ZipInfo("unknown.txt"), b"Ignored member")
    content = bytearray(buffer.getvalue())
    struct.pack_into("<HH", content, len(content) - 22 + 8, 1, 1)
    with pytest.raises(SnapshotFormatError, match="invalid entry count"):
        SnapshotStore(tmp_path).install([bytes(content)], NOW)


@pytest.mark.parametrize("both_headers", [False, True])
def test_rejects_stored_csv_truncated_to_valid_prefix(tmp_path: Path, both_headers: bool) -> None:
    csv = (FIXTURES / CSV_NAME).read_bytes()
    prefix = b"".join(csv.splitlines(keepends=True)[:2])
    original = archive_for(csv)
    store = SnapshotStore(tmp_path)
    active = store.install([original], NOW)

    content = bytearray(original)
    central = content.index(b"PK\x01\x02")
    struct.pack_into("<III", content, central + 16, crc32(prefix), len(prefix), len(prefix))
    if both_headers:
        struct.pack_into("<III", content, 14, crc32(prefix), len(prefix), len(prefix))
    with pytest.raises(SnapshotFormatError):
        store.install([bytes(content)], NOW)
    assert store.get() == active
    assert len(list(active.search("élia graphx-fixture", 10))) == 2


def test_rejects_forged_next_zip_header_offset_with_truncated_csv(tmp_path: Path) -> None:
    csv = (FIXTURES / CSV_NAME).read_bytes()
    prefix = b"".join(csv.splitlines(keepends=True)[:2])
    buffer = io.BytesIO()
    with ZipFile(buffer, "w") as archive:
        archive.writestr(ZipInfo(CSV_NAME), csv)
        archive.writestr(ZipInfo("ignored.txt"), b"other member")
    original = buffer.getvalue()
    store = SnapshotStore(tmp_path)
    active = store.install([original], NOW)

    content = bytearray(original)
    central = content.index(b"PK\x01\x02")
    other_central = content.index(b"PK\x01\x02", central + 4)
    for position in (14, central + 16):
        struct.pack_into("<III", content, position, crc32(prefix), len(prefix), len(prefix))
    struct.pack_into("<I", content, other_central + 42, content.index(csv) + len(prefix))

    with pytest.raises(SnapshotFormatError, match="invalid local ZIP header"):
        store.install([bytes(content)], NOW)
    assert store.get() == active
    assert len(list(active.search("élia graphx-fixture", 10))) == 2


@pytest.mark.parametrize(("offset", "value"), [(6, 8), (8, ZIP_DEFLATED), (14, 0)])
def test_rejects_mismatching_local_zip_fields(tmp_path: Path, offset: int, value: int) -> None:
    content = bytearray(archive_for((FIXTURES / CSV_NAME).read_bytes()))
    struct.pack_into("<H", content, offset, value)
    with pytest.raises(SnapshotFormatError, match="ZIP headers disagree"):
        SnapshotStore(tmp_path).install([bytes(content)], NOW)


@pytest.mark.parametrize("method", [ZIP_STORED, ZIP_DEFLATED])
@pytest.mark.parametrize("signed", [False, True])
def test_validates_zip_data_descriptor(tmp_path: Path, method: int, signed: bool) -> None:
    class UnseekableBuffer(io.BytesIO):
        def seek(self, offset: int, whence: int = 0, /) -> int:
            raise OSError("unseekable stream")

    buffer = UnseekableBuffer()
    with ZipFile(buffer, "w") as archive:
        archive.writestr(
            ZipInfo(CSV_NAME), (FIXTURES / CSV_NAME).read_bytes(), compress_type=method
        )
    content = bytearray(buffer.getvalue())
    central = content.index(b"PK\x01\x02")
    if not signed:
        del content[central - 16 : central - 12]
        central -= 4
        struct.pack_into("<I", content, len(content) - 22 + 16, central)

    store = SnapshotStore(tmp_path)
    active = store.install([bytes(content)], NOW)
    assert len(list(active.search("élia graphx-fixture", 10))) == 2
    content[central - 12] ^= 1  # Flip one bit of the descriptor CRC.
    with pytest.raises(SnapshotFormatError, match="descriptor disagrees"):
        store.install([bytes(content)], NOW)
    assert store.get() == active


def test_rejects_deflate_stream_with_valid_crc_for_truncated_csv_prefix(tmp_path: Path) -> None:
    csv = (FIXTURES / CSV_NAME).read_bytes()
    prefix = b"".join(csv.splitlines(keepends=True)[:2])
    buffer = io.BytesIO()
    with ZipFile(buffer, "w") as archive:
        archive.writestr(ZipInfo(CSV_NAME), csv, compress_type=ZIP_DEFLATED)
    content = bytearray(buffer.getvalue())
    central = content.index(b"PK\x01\x02")
    for position in (14, central + 16):
        struct.pack_into("<I", content, position, crc32(prefix))
        struct.pack_into("<I", content, position + 8, len(prefix))
    with pytest.raises(SnapshotFormatError, match="size does not match"):
        SnapshotStore(tmp_path).install([bytes(content)], NOW)


@pytest.mark.parametrize("error", [TimeoutError(), URLError(TimeoutError())])
def test_download_maps_timeouts(monkeypatch: pytest.MonkeyPatch, error: OSError) -> None:
    class Opener:
        def open(self, *args: object, **kwargs: object) -> None:
            raise error

    monkeypatch.setattr(icij_refresh, "build_opener", lambda *args: Opener())
    with pytest.raises(TransientAdapterError) as timeout:
        list(icij_refresh._download(100))
    assert timeout.value.code is ErrorCode.SOURCE_TIMEOUT


def test_download_returns_retry_after_on_http_429(monkeypatch: pytest.MonkeyPatch) -> None:
    class Opener:
        def open(self, *args: object, **kwargs: object) -> None:
            headers = Message()
            headers["Retry-After"] = "42"
            raise HTTPError(ARCHIVE_URL, 429, "rate limited", headers, io.BytesIO())

    monkeypatch.setattr(icij_refresh, "build_opener", lambda *args: Opener())
    with pytest.raises(RateLimitedError) as limited:
        list(icij_refresh._download(100))
    assert limited.value.code is ErrorCode.SOURCE_RATE_LIMITED
    assert limited.value.retry_after_seconds == 42


def test_download_deadline_includes_waiting_for_response_headers(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    release = Event()

    class Opener:
        def open(self, *args: object, **kwargs: object) -> None:
            release.wait(5)
            raise AssertionError("socket read did not use a hard deadline")

    monkeypatch.setattr(icij_refresh, "build_opener", lambda *args: Opener())
    monkeypatch.setattr(icij_refresh, "_DOWNLOAD_TIMEOUT", 0.02)
    try:
        with pytest.raises(TransientAdapterError) as failure:
            list(icij_refresh._download(100))
    finally:
        release.set()
    assert failure.value.code is ErrorCode.SOURCE_TIMEOUT
