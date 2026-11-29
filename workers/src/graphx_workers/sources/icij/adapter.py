"""Offline person discovery against a prepared ICIJ snapshot."""

import asyncio
import sqlite3
from contextlib import aclosing, closing
from datetime import UTC, datetime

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
from graphx_workers.sources.icij.snapshot import (
    ARCHIVE_NAME,
    ARCHIVE_URL,
    CSV_NAME,
    Officer,
    Snapshot,
    SnapshotFormatError,
    SnapshotStore,
    name_key,
)

RAW_REF = "artifact:icij:officers"
_RESULT_MAX_BYTES = 1024 * 1024
_EMPTY_RESULT_BYTES = len(b'{"records":[],"claims":[]}')


class ICIJAdapter:
    metadata = AdapterMetadata("icij", "icij-adapter/1.0.0", frozenset({"search_subject"}))

    def __init__(self, snapshots: SnapshotStore) -> None:
        self._snapshots = snapshots

    async def collect(self, request: CollectRequest, context: AdapterContext) -> CollectResult:
        normalized_name = name_key(request.query.name or "")
        if (
            request.operation not in self.metadata.supported_operations
            or request.purpose != "subject_discovery"
            or request.query.type != "person"
            or not normalized_name
        ):
            raise PermanentAdapterError(
                ErrorCode.SOURCE_UNSUPPORTED_OPERATION,
                "ICIJ supports person discovery by name",
            )
        try:
            snapshot, artifact = await self._evidence(context)
            await snapshot.verify_index()
            collected = await self._collect_matches(snapshot, artifact, request, normalized_name)
            if datetime.now(UTC) >= context.deadline:
                raise TimeoutError
            return collected
        except (SnapshotFormatError, sqlite3.DatabaseError, UnicodeError) as error:
            raise PermanentAdapterError(
                ErrorCode.SOURCE_FORMAT_CHANGED, "ICIJ snapshot has an incompatible format"
            ) from error
        except TimeoutError as error:
            raise TransientAdapterError(
                ErrorCode.SOURCE_TIMEOUT, "ICIJ lookup timed out"
            ) from error
        except OSError as error:
            raise TransientAdapterError(
                ErrorCode.SOURCE_UNAVAILABLE, "ICIJ snapshot is unavailable"
            ) from error

    async def _evidence(self, context: AdapterContext) -> tuple[Snapshot, ArtifactReference]:
        for artifact in context.saved_artifacts:
            if artifact.local_ref == RAW_REF:
                snapshot = await asyncio.to_thread(self._snapshots.get, artifact.sha256)
                if (
                    artifact.byte_size != snapshot.byte_size
                    or artifact.kind != "raw_response"
                    or artifact.media_type != "application/zip"
                    or str(artifact.source_uri) != ARCHIVE_URL
                ):
                    raise SnapshotFormatError("ICIJ evidence metadata is inconsistent")
                return snapshot, artifact

        snapshot = await asyncio.to_thread(self._snapshots.get)
        async with aclosing(snapshot.archive_chunks()) as chunks:
            artifact = await context.save_artifact(
                chunks,
                "application/zip",
                local_ref=RAW_REF,
                kind="raw_response",
                source_uri=ARCHIVE_URL,
                retrieved_at=snapshot.retrieved_at,
                original_filename=ARCHIVE_NAME,
            )
        return snapshot, artifact

    async def _collect_matches(
        self, snapshot: Snapshot, artifact: ArtifactReference, request: CollectRequest, name: str
    ) -> CollectResult:
        limit = min(request.limits.max_bytes, _RESULT_MAX_BYTES)
        size = _EMPTY_RESULT_BYTES
        records: list[SourceRecord] = []
        claims: list[Claim] = []
        # Each pair uses at least one byte, so even a nonstandard command yields a bounded LIMIT.
        row_limit = min(request.limits.max_records, limit)
        with closing(snapshot.search(name, row_limit)) as matches:
            for officer in matches:
                await asyncio.sleep(0)
                record, claim = _map_officer(officer, artifact.local_ref)
                size += len(record.model_dump_json().encode()) + len(
                    claim.model_dump_json().encode()
                )
                if records:
                    size += 2  # One comma in each array.
                if size > limit:
                    if records:
                        break
                    raise AdapterError(
                        ErrorCode.CONTRACT_VALIDATION_FAILED, "ICIJ match exceeds the result budget"
                    )
                records.append(record)
                claims.append(claim)
        return CollectResult(
            outcome="succeeded" if records else "not_found",
            adapter_version=self.metadata.version,
            parser_version="icij-officers-csv/1.0.0",
            mapping_version="icij-officer-mapper/1.0.0",
            normalization_version="icij-name-normalization/1.0.0",
            artifacts=[artifact],
            records=records,
            claims=claims,
        )


def _map_officer(officer: Officer, artifact_ref: str) -> tuple[SourceRecord, Claim]:
    node_id = officer.fields["node_id"]
    name = officer.fields["name"]
    record = SourceRecord(
        local_ref=f"officer:{node_id}",
        artifact_local_ref=artifact_ref,
        external_id=node_id,
        record_type="Officer",
        schema_version="icij-officer/1",
        raw_data=officer.fields,
    )
    claim = Claim(
        claim_kind="attribute",
        subject_local_ref=record.local_ref,
        predicate="name",
        raw_value=name,
        normalized_value=officer.normalized_name,
        evidence_locator={"csv_file": CSV_NAME, "csv_row": officer.row_number},
        evidence_excerpt=name,
    )
    return record, claim
