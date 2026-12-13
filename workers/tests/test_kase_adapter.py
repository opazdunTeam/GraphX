from collections.abc import AsyncIterator
from datetime import UTC, datetime, timedelta
from io import BytesIO
from pathlib import Path
from typing import cast

import pytest
from pypdf import PdfWriter
from pypdf.generic import DecodedStreamObject
from test_fixture_adapter import RecordingContext

from graphx_workers.contracts.messages import CollectLimits, SourceQuery
from graphx_workers.contracts.results import SourceResultManifest
from graphx_workers.contracts.schema import ContractSchemaRegistry
from graphx_workers.sdk import (
    AdapterContext,
    ArtifactReference,
    CollectRequest,
    ErrorCode,
    PermanentAdapterError,
    TransientAdapterError,
)
from graphx_workers.sources.kase import adapter
from graphx_workers.sources.kase.adapter import ANNUAL, NOTICE, KASEAdapter
from graphx_workers.sources.kase.parser import (
    ORGANIZATION,
    TITLE,
    extract_page,
    parse_disclosure,
    validate_annual_cover,
)
from graphx_workers.sources.kase.pdf_page import MAX_STREAM_BYTES
from graphx_workers.sources.kase.search import SEARCH_VERSION, match_issuer

DISCLOSURE = f"""8 апреля 2024, г. Астана, Казахстан
{TITLE}
{ORGANIZATION}
Директор по кадрам
Иван Примеров, директор по кадрам, член правления, сложил свои полномочия с 3 апреля 2024 года.
Ожидается, что Олег Тестов, член правления Компании, будет назначен на
должность директора по развитию."""


class KASEContext(RecordingContext):
    async def download_artifact(self, reference: ArtifactReference) -> AsyncIterator[bytes]:
        yield self.saved_content[self.saved_artifacts.index(reference)]


def request(name: str = "kzap") -> CollectRequest:
    return CollectRequest(
        operation="search_subject",
        purpose="subject_discovery",
        query=SourceQuery(type="organization", name=name),
        limits=CollectLimits(max_records=5, max_bytes=4096, timeout_seconds=30),
        deadline=datetime.now(UTC) + timedelta(seconds=30),
    )


@pytest.mark.parametrize(
    ("name", "method"),
    [
        ("  kZaP  ", "ticker"),
        ("ＫＺＡＰ", "ticker"),
        (ORGANIZATION, "exact_name"),
        ("АО НАК «Казатомпром»", "exact_name"),
        ("Kazatomprom NAC JSC", "exact_name"),
        ("Joint Stock Company Kazatomprom", "exact_name"),
        ("Каз-Атом Пром", "exact_name"),
        ("казатом", "name_prefix"),
        ("NAC Kazatom", "name_prefix"),
        ("Казатомпорм", "name_typo"),
        ("АО «Казтомпром»", "name_typo"),
        ("KAZATMPRM JSC", "name_typo"),
    ],
)
def test_issuer_search_accepts_supported_name_variants(name: str, method: str) -> None:
    assert match_issuer(name, None) == method


@pytest.mark.parametrize(
    "name",
    [
        "Каз",
        "Национальная атомная компания",
        "Росатом",
        "Росатомпром",
        "Kazatomprom Logistics",
        "Казатомпром-Сауран",
        "Kazatomprom LLP",
        "KZAM",
        "KZAP1",
        "Kazatomprom2",
        "Казахтелеком",
        "а" * 500,
    ],
)
def test_issuer_search_does_not_match_unrelated_or_ambiguous_names(name: str) -> None:
    assert match_issuer(name, None) is None


def test_issuer_search_respects_explicit_ticker() -> None:
    assert match_issuer(None, " kzap ") == "ticker"
    assert match_issuer("Казатомпром", "KZAM") is None


@pytest.mark.asyncio
async def test_discovery_recovers_the_same_immutable_pdf(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    original = b"%PDF- original"
    path = tmp_path / NOTICE.filename
    path.write_bytes(original)
    context = KASEContext()

    async def extract(content: bytes, page: int) -> str:
        assert content == original and context.saved_content == [original]
        assert page == NOTICE.page
        return DISCLOSURE

    monkeypatch.setattr(adapter, "extract_page", extract)
    source = KASEAdapter(tmp_path, 1024)
    result = await source.collect(request(), cast(AdapterContext, context))
    assert result.outcome == "succeeded"
    assert result.records[0].record_type == "organization"
    assert result.claims[0].raw_value == ORGANIZATION
    assert result.claims[0].qualifiers["kase_issuer_search"] == {
        "version": SEARCH_VERSION,
        "method": "ticker",
    }
    path.write_bytes(b"replacement")
    assert await source.collect(request(), cast(AdapterContext, context)) == result
    not_found = await source.collect(request("different issuer"), cast(AdapterContext, context))
    assert not_found.outcome == "not_found"
    assert not_found.artifacts == result.artifacts
    assert not not_found.records and not not_found.claims


@pytest.mark.asyncio
async def test_missing_oversized_and_malformed_pdf(tmp_path: Path) -> None:
    context = KASEContext()
    source = KASEAdapter(tmp_path, 16)
    with pytest.raises(TransientAdapterError) as missing:
        await source.collect(request(), cast(AdapterContext, context))
    assert missing.value.code == ErrorCode.SOURCE_UNAVAILABLE
    path = tmp_path / NOTICE.filename
    path.write_bytes(b"x" * 17)
    with pytest.raises(PermanentAdapterError) as oversized:
        await source.collect(request(), cast(AdapterContext, context))
    assert oversized.value.code == ErrorCode.SOURCE_INVALID_RESPONSE
    assert not context.saved_artifacts
    path.write_bytes(b"<html>")
    with pytest.raises(PermanentAdapterError) as wrong_type:
        await source.collect(request(), cast(AdapterContext, context))
    assert wrong_type.value.code == ErrorCode.SOURCE_INVALID_RESPONSE
    assert not context.saved_artifacts
    path.write_bytes(b"%PDF- invalid")
    with pytest.raises(PermanentAdapterError) as malformed:
        await source.collect(request(), cast(AdapterContext, context))
    assert malformed.value.code == ErrorCode.SOURCE_FORMAT_CHANGED
    assert context.saved_content == [b"%PDF- invalid"]


@pytest.mark.asyncio
async def test_enrichment_maps_temporal_claims_with_pdf_locators(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    context = KASEContext()
    (tmp_path / NOTICE.filename).write_bytes(b"%PDF- notice")
    (tmp_path / ANNUAL.filename).write_bytes(b"%PDF- annual")

    async def extract(content: bytes, page: int) -> str:
        assert content == context.saved_content[-1]
        if content == b"%PDF- notice":
            assert page == NOTICE.page
            return DISCLOSURE + (
                "\nДиректор по сбыту\nПётр Макетов, директор по сбыту, член правления, "
                "был назначен с 4 апреля 2024 года."
            )
        if page == 1:
            return "1\nKAZATOMPROM\nINTEGRATED ANNUAL REPORT 2021"
        assert page == ANNUAL.page
        return (
            "4.5.2. Management Board\n(as of 31 December 2021)\n"
            "Alice Example\nChairman of the Management Board\nYear of birth 1900\n"
            "Professional experience 2020 – present – NAC Kazatomprom JSC."
        )

    monkeypatch.setattr(adapter, "extract_page", extract)
    query = request("NAC Kazatom").model_copy(
        update={
            "purpose": "enrichment",
            "limits": CollectLimits(max_records=5, max_bytes=16_384, timeout_seconds=30),
        }
    )
    result = await KASEAdapter(tmp_path, 1024).collect(query, cast(AdapterContext, context))
    assert len(result.records) == 5 and len(result.artifacts) == 2
    assert result.records[0].external_id == "KZAP"
    assert result.claims[0].raw_value == ORGANIZATION
    assert result.claims[0].qualifiers["kase_issuer_search"] == {
        "version": SEARCH_VERSION,
        "method": "name_prefix",
    }
    by_predicate = {claim.predicate: claim for claim in result.claims}
    for predicate, effective_date in (
        ("role_termination", "2024-04-03"),
        ("role_appointment", "2024-04-04"),
    ):
        event = by_predicate[predicate]
        assert event.claim_kind == "event" and event.temporal_basis == "explicit"
        assert event.qualifiers["event_date"] == effective_date
        assert event.object_local_ref == result.records[0].local_ref
        assert event.evidence_locator["page_number"] == 1
    forecast = by_predicate["expected_organization_role"]
    assert forecast.claim_kind == "attribute" and forecast.qualifiers["status"] == "expected"
    assert forecast.temporal_basis == "unknown" and "event_date" not in forecast.qualifiers
    snapshot = by_predicate["organization_role"]
    assert snapshot.claim_kind == "relationship" and snapshot.temporal_basis == "snapshot"
    assert snapshot.snapshot_at == datetime(2021, 12, 31, tzinfo=UTC)
    assert snapshot.evidence_locator["page_number"] == 172
    assert snapshot.subject_local_ref == result.records[1].local_ref
    assert result.records[1].artifact_local_ref == ANNUAL.ref
    for claim in result.claims:
        assert claim.valid_from is claim.valid_to is None
        assert claim.valid_from_precision == claim.valid_to_precision == "unknown"
    manifest = SourceResultManifest(
        schema_version=1,
        job_id=context.job_id,
        attempt_no=context.attempt_no,
        record_count=len(result.records),
        records=result.records,
        claims=result.claims,
    )
    schemas = Path(__file__).resolve().parents[2] / "contracts" / "schemas"
    ContractSchemaRegistry(schemas).validate_manifest_json(manifest.model_dump_json())


def test_disclosure_rejects_an_invalid_effective_date() -> None:
    with pytest.raises(PermanentAdapterError) as failure:
        parse_disclosure(DISCLOSURE.replace("3 апреля", "31 апреля"))
    assert failure.value.code == ErrorCode.SOURCE_FORMAT_CHANGED


@pytest.mark.parametrize(
    ("source_phrase", "replacement"),
    [
        ("сложил свои полномочия", "не был назначен"),
        ("Ожидается, что", "Возможно, что"),
    ],
)
def test_disclosure_requires_both_evidence_blocks(source_phrase: str, replacement: str) -> None:
    text = DISCLOSURE.replace(source_phrase, replacement)
    with pytest.raises(PermanentAdapterError) as failure:
        parse_disclosure(text)
    assert failure.value.code == ErrorCode.SOURCE_FORMAT_CHANGED


def test_annual_cover_rejects_another_issuer() -> None:
    with pytest.raises(PermanentAdapterError) as failure:
        validate_annual_cover("ANOTHER ISSUER\nINTEGRATED ANNUAL REPORT 2021\nNAC Kazatomprom JSC.")
    assert failure.value.code == ErrorCode.SOURCE_FORMAT_CHANGED


@pytest.mark.asyncio
async def test_pdf_rejects_an_over_budget_decoded_page() -> None:
    writer = PdfWriter()
    page = writer.add_blank_page(width=100, height=100)
    content = DecodedStreamObject()
    content.set_data(b" " * MAX_STREAM_BYTES + b"BT ET")
    page.replace_contents(content.flate_encode())
    with BytesIO() as raw:
        writer.write(raw)
        with pytest.raises(PermanentAdapterError) as failure:
            await extract_page(raw.getvalue(), 1)
    assert failure.value.code == ErrorCode.SOURCE_FORMAT_CHANGED
