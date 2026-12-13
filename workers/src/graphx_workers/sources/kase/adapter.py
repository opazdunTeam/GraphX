"""KASE discovery and enrichment on a prepared pair of public KZAP PDFs."""

import asyncio
from dataclasses import dataclass
from datetime import UTC, datetime, time, timedelta, timezone
from pathlib import Path
from typing import Any

from graphx_workers.sdk import (
    AdapterContext,
    AdapterError,
    AdapterMetadata,
    ArtifactReference,
    Claim,
    CollectRequest,
    CollectResult,
    ErrorCode,
    PermanentAdapterError,
    SourceRecord,
    TransientAdapterError,
)
from graphx_workers.sources.kase.parser import (
    RoleStatement,
    extract_page,
    format_changed,
    parse_disclosure,
    parse_snapshot,
    validate_annual_cover,
)
from graphx_workers.sources.kase.pdf_page import MAX_PDF_BYTES
from graphx_workers.sources.kase.search import SEARCH_VERSION, TICKER, match_issuer

KAZAKHSTAN_TIME = timezone(timedelta(hours=5))
ORGANIZATION_REF = f"issuer:{TICKER}"
SCHEMA_VERSION = "kase-kzap/1"


@dataclass(frozen=True)
class Document:
    ref: str
    filename: str
    page: int
    published_at: datetime | None = None

    @property
    def uri(self) -> str:
        return f"https://kase.kz/files/emitters/KZAP/{self.filename}"


NOTICE = Document(
    "disclosure",
    "kzap_relizs_080424_36.pdf",
    1,
    datetime(2024, 4, 8, 14, 32, tzinfo=KAZAKHSTAN_TIME),
)
ANNUAL = Document("annual-report", "kzapp_2021_eng.pdf", 172)


def _name_key(name: str) -> str:
    return " ".join(name.casefold().split())


class KASEAdapter:
    metadata = AdapterMetadata("kase", "kase-kzap-adapter/1.1.0", frozenset({"search_subject"}))

    def __init__(self, directory: Path, artifact_max_bytes: int) -> None:
        self._directory = directory
        self._max_bytes = min(artifact_max_bytes, MAX_PDF_BYTES)

    async def collect(self, request: CollectRequest, context: AdapterContext) -> CollectResult:
        if (
            request.operation not in self.metadata.supported_operations
            or request.purpose not in {"subject_discovery", "enrichment"}
            or request.query.type != "organization"
        ):
            raise PermanentAdapterError(
                ErrorCode.SOURCE_UNSUPPORTED_OPERATION,
                "KASE supports organization discovery and enrichment",
            )
        notice, text = await self._page(NOTICE, context)
        name, fragment, statements = parse_disclosure(text)
        artifacts = [notice]
        records: list[SourceRecord] = []
        claims: list[Claim] = []
        warnings: list[str] = []
        search_method = match_issuer(
            request.query.name, (request.query.identifiers or {}).get("ticker")
        )
        if search_method is not None:
            records.append(
                SourceRecord(
                    local_ref=ORGANIZATION_REF,
                    artifact_local_ref=notice.local_ref,
                    record_type="organization",
                    external_id=TICKER,
                    schema_version=SCHEMA_VERSION,
                    raw_data={"name": name},
                )
            )
            claims.append(
                _name_claim(
                    ORGANIZATION_REF,
                    name,
                    NOTICE.page,
                    fragment,
                    qualifiers={
                        "kase_issuer_search": {"version": SEARCH_VERSION, "method": search_method}
                    },
                )
            )
            if request.purpose == "enrichment":
                annual, text = await self._page(ANNUAL, context)
                artifacts.append(annual)
                rows = [(ANNUAL, parse_snapshot(text)), *((NOTICE, row) for row in statements)]
                for index, (document, row) in enumerate(rows, start=1):
                    if len(records) >= request.limits.max_records:
                        warnings.append("KASE result limited by max_records")
                        break
                    record, name_claim, role_claim = _map_role(document, row, index)
                    records.append(record)
                    claims.extend((name_claim, role_claim))
        result = CollectResult(
            outcome="succeeded" if records else "not_found",
            adapter_version=self.metadata.version,
            parser_version="kase-kzap-pdf/1.0.0",
            mapping_version="kase-kzap-mapper/1.1.0",
            normalization_version="kase-kzap-name/1.0.0",
            artifacts=artifacts,
            records=records,
            claims=claims,
            warnings=warnings,
        )
        payload = result.model_dump_json(include={"records", "claims"}).encode("utf-8")
        if len(payload) > request.limits.max_bytes:
            raise AdapterError(
                ErrorCode.CONTRACT_VALIDATION_FAILED, "KASE result exceeds the result budget"
            )
        return result

    async def _page(
        self, document: Document, context: AdapterContext
    ) -> tuple[ArtifactReference, str]:
        existing = next(
            (item for item in context.saved_artifacts if item.local_ref == document.ref), None
        )
        if existing is not None:
            if (
                existing.byte_size > self._max_bytes
                or existing.kind != "document"
                or existing.media_type != "application/pdf"
                or str(existing.source_uri) != document.uri
                or existing.published_at != document.published_at
            ):
                raise format_changed()
            content = b"".join([chunk async for chunk in context.download_artifact(existing)])
            artifact = existing
        else:
            try:
                content = await asyncio.to_thread(self._read, document.filename)
            except OSError as error:
                raise TransientAdapterError(
                    ErrorCode.SOURCE_UNAVAILABLE, "Prepared KASE PDF is unavailable"
                ) from error
            if len(content) > self._max_bytes:
                raise PermanentAdapterError(
                    ErrorCode.SOURCE_INVALID_RESPONSE, "Prepared KASE PDF exceeds the size limit"
                )
            if not content.startswith(b"%PDF-"):
                raise PermanentAdapterError(
                    ErrorCode.SOURCE_INVALID_RESPONSE, "Prepared KASE file lacks a PDF signature"
                )
            artifact = await context.save_artifact(
                content,
                "application/pdf",
                local_ref=document.ref,
                kind="document",
                source_uri=document.uri,
                retrieved_at=datetime.now(UTC),
                published_at=document.published_at,
                original_filename=document.filename,
            )
        if document is ANNUAL:
            validate_annual_cover(await extract_page(content, 1))
        return artifact, await extract_page(content, document.page)

    def _read(self, filename: str) -> bytes:
        path = self._directory / filename
        if not path.is_file():
            raise FileNotFoundError
        with path.open("rb") as stream:
            return stream.read(self._max_bytes + 1)


def _name_claim(
    ref: str, name: str, page: int, fragment: str, *, qualifiers: dict[str, Any] | None = None
) -> Claim:
    return Claim(
        claim_kind="attribute",
        subject_local_ref=ref,
        predicate="name",
        raw_value=name,
        normalized_value=_name_key(name),
        qualifiers=qualifiers or {},
        evidence_locator={"page_number": page, "fragment": fragment},
        evidence_excerpt=name,
    )


def _map_role(
    document: Document, row: RoleStatement, index: int
) -> tuple[SourceRecord, Claim, Claim]:
    ref = f"{document.ref}:person:{index}"
    record = SourceRecord(
        local_ref=ref,
        artifact_local_ref=document.ref,
        record_type="person",
        schema_version=SCHEMA_VERSION,
        raw_data={"name": row.person, "role": row.role},
    )
    name = _name_claim(ref, row.person, document.page, row.fragment)
    evidence: dict[str, Any] = {"page_number": document.page, "fragment": row.fragment}
    if row.kind == "snapshot":
        assert row.date is not None
        role = Claim(
            claim_kind="relationship",
            subject_local_ref=ref,
            predicate="organization_role",
            object_local_ref=ORGANIZATION_REF,
            raw_value=row.role,
            qualifiers={"snapshot_date_raw": row.raw_date},
            temporal_basis="snapshot",
            snapshot_at=datetime.combine(row.date, time.min, tzinfo=UTC),
            evidence_locator=evidence,
            evidence_excerpt=row.fragment,
        )
    elif row.kind == "expected":
        role = Claim(
            claim_kind="attribute",
            subject_local_ref=ref,
            predicate="expected_organization_role",
            raw_value=row.role,
            qualifiers={"status": "expected", "issuer_ticker": "KZAP"},
            evidence_locator=evidence,
            evidence_excerpt=row.fragment,
        )
    else:
        assert row.date is not None
        role = Claim(
            claim_kind="event",
            subject_local_ref=ref,
            predicate=f"role_{row.kind}",
            object_local_ref=ORGANIZATION_REF,
            raw_value=row.role,
            qualifiers={
                "event_date": row.date.isoformat(),
                "event_date_raw": row.raw_date,
                "event_date_precision": "day",
            },
            temporal_basis="explicit",
            evidence_locator=evidence,
            evidence_excerpt=row.fragment,
        )
    return record, name, role
