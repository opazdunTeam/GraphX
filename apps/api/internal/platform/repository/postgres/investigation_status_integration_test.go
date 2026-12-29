//go:build integration

package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func TestReadInvestigationStatus(t *testing.T) {
	withMigrationTx(t, func(ctx context.Context, tx pgx.Tx) {
		seedIngestionChain(t, ctx, tx)
		const nameClaimID = "70000000-0000-4000-8000-000000000022"
		seedAttributeClaim(t, ctx, tx, "70000000-0000-4000-8000-000000000021", "name", `" "`)
		seedAttributeClaim(t, ctx, tx, nameClaimID, "name", `"Ada"`)
		seedProjectionEntities(t, ctx, tx)
		const otherInvestigation = "11000000-0000-4000-8000-000000000022"
		const emptyInvestigation = "11000000-0000-4000-8000-000000000023"
		seedRunningInvestigation(t, ctx, tx, otherInvestigation, "Other subject")
		seedRunningInvestigation(t, ctx, tx, emptyInvestigation, "Empty")
		seedInitialResolution(t, ctx, tx,
			"80000000-0000-4000-8000-000000000001", "80000000-0000-4000-8000-000000000021",
			"81000000-0000-4000-8000-000000000021", "82000000-0000-4000-8000-000000000021",
			"83000000-0000-4000-8000-000000000021",
		)
		if _, err := tx.Exec(ctx, `
			insert into source_records (id, processing_run_id, local_ref, record_type, schema_version, raw_data)
			values ('60000000-0000-4000-8000-000000000022', $1, 'second', 'person', 'fixture/1', '{"name":"Bob"}')
		`, testRunID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `
			insert into match_reviews (id, source_record_id)
			values ('80000000-0000-4000-8000-000000000022', '60000000-0000-4000-8000-000000000022')
		`); err != nil {
			t.Fatal(err)
		}
		const retryJob = "20000000-0000-4000-8000-000000000024"
		if _, err := tx.Exec(ctx, `
			insert into source_jobs (id, investigation_id, source_id, operation, purpose, request_hash, idempotency_key)
			values ($1, $2, $3, 'collect', 'subject_discovery', 'status-retry', 'status-retry'),
			       ('20000000-0000-4000-8000-000000000025', $4, $3, 'collect', 'subject_discovery', 'status-other', 'status-other')
		`, retryJob, testInvestigationID, testSourceID, otherInvestigation); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `
			update source_jobs set status = 'retry_wait', next_attempt_at = now() + interval '1 minute',
				last_error_code = 'SOURCE_TIMEOUT', last_error_message = 'private diagnostic'
			where id = $1
		`, retryJob); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "update source_jobs set status = 'succeeded', finished_at = now() where id = $1", testJobID); err != nil {
			t.Fatal(err)
		}

		id := uuid.MustParse(testInvestigationID)
		snapshot, err := readInvestigationStatus(ctx, tx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		summary := snapshot.Summarize()
		if snapshot.ReviewCount != 2 || len(summary.Sources) != 1 || summary.Sources[0].RecordCount != 2 {
			t.Fatalf("status should count both source records and both reviews: %#v / %#v", snapshot, summary)
		}
		records, err := listInvestigationSourceRecords(ctx, tx, id, summary.Sources[0].Code, nil)
		if err != nil || len(records) != 2 {
			t.Fatalf("source records = %#v, %v", records, err)
		}
		first, second := records[0], records[1]
		if first.EvidenceClaimID == nil || first.EvidenceClaimID.String() != nameClaimID ||
			first.EntityID == nil || first.ReviewID == nil ||
			second.Name == nil || *second.Name != "Bob" || second.EntityID != nil || second.ReviewID == nil ||
			first.Purpose != "subject_discovery" {
			t.Fatalf("source records lost display or provenance: %#v", records)
		}
		next, err := listInvestigationSourceRecords(ctx, tx, id, summary.Sources[0].Code, &first.ID)
		if err != nil || len(next) != 1 || next[0].ID != second.ID {
			t.Fatalf("page after first record = %#v, %v", next, err)
		}
		otherRecords, err := listInvestigationSourceRecords(ctx, tx, uuid.MustParse(otherInvestigation), summary.Sources[0].Code, nil)
		if err != nil || len(otherRecords) != 0 {
			t.Fatalf("source records leaked to other investigation: %#v, %v", otherRecords, err)
		}
		if _, err := listInvestigationSourceRecords(ctx, tx, id, "unknown-source", nil); !errors.Is(err, apperrors.ErrNotFound) {
			t.Fatalf("unassigned source lookup = %v, want not found", err)
		}
		if snapshot.Status != "running" || snapshot.Stage != "subject_discovery" || snapshot.StateVersion != 1 ||
			snapshot.PendingReviewCount != 1 || summary.KnownJobs != 2 || summary.ActiveJobs != 1 ||
			summary.SucceededJobs != 1 || len(summary.Sources) != 1 || summary.Sources[0].Status != "retry_wait" ||
			summary.Sources[0].NextAttemptAt == nil || summary.Sources[0].ErrorCode == nil || *summary.Sources[0].ErrorCode != "SOURCE_TIMEOUT" {
			t.Fatalf("snapshot = %+v, summary = %+v", snapshot, summary)
		}
		other, err := readInvestigationStatus(ctx, tx, uuid.MustParse(otherInvestigation), nil)
		if err != nil || len(other.Jobs) != 1 || other.PendingReviewCount != 0 {
			t.Fatalf("other investigation = %+v, %v", other, err)
		}
		empty, err := readInvestigationStatus(ctx, tx, uuid.MustParse(emptyInvestigation), nil)
		if err != nil || empty.Status != "running" || len(empty.Jobs) != 0 || empty.PendingReviewCount != 0 {
			t.Fatalf("empty investigation = %+v, %v", empty, err)
		}
		if _, err := readInvestigationStatus(ctx, tx, uuid.Nil, nil); !errors.Is(err, apperrors.ErrNotFound) {
			t.Fatalf("missing investigation error = %v", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into match_decisions (
				id, match_review_id, candidate_set_version, supersedes_decision_id,
				expected_lock_version, decision, actor_type, reason, created_at
			) values (
				'82000000-0000-4000-8000-000000000022', '80000000-0000-4000-8000-000000000021',
				1, '82000000-0000-4000-8000-000000000021', 2, 'revert', 'user', 'Correction',
				now() + interval '1 minute'
			)
		`); err != nil {
			t.Fatal(err)
		}
		reopened, err := readInvestigationStatus(ctx, tx, id, nil)
		if err != nil || reopened.PendingReviewCount != 2 || !reopened.UpdatedAt.Equal(snapshot.UpdatedAt.Add(time.Minute)) {
			t.Fatalf("reopened investigation = %+v, %v", reopened, err)
		}
		assertStatusIndexPaths(t, ctx, tx, id)
	})
}

func TestICIJDiscoveryShowsLatestOfficerVersion(t *testing.T) {
	withMigrationTx(t, func(ctx context.Context, tx pgx.Tx) {
		var sourceID string
		if err := tx.QueryRow(ctx, "select id from sources where code = 'icij'").Scan(&sourceID); err != nil {
			t.Fatal(err)
		}
		seedIngestionChainForSource(t, ctx, tx, sourceID)
		oldID, newID, newestID, otherID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		if _, err := tx.Exec(ctx, `
			with inserted as (
				insert into source_records (id, processing_run_id, local_ref, external_id,
				                            record_type, schema_version, raw_data, created_at)
			select version.id, $1, version.id::text, version.node, 'Officer', 'icij-officer/1',
				       jsonb_build_object('name', 'Alex', 'sourceID', 'Test provider',
				                          'node_id', version.node, 'countries', version.country,
				                          'valid_until', 'Provider data is current through ' || version.year),
				       now() - version.import_age
			from (values ($2::uuid, '20', 'GB', '2017', interval '0 days'),
				             ($3::uuid, '20', 'GB', '2018', interval '1 day'),
			             ($4::uuid, '20', 'GB', '2018', interval '1 hour'),
			             ($5::uuid, '50', 'GB', '2018', interval '2 days'))
					as version(id, node, country, year, import_age)
				returning id
			)
			insert into claims (id, subject_source_record_id, kind, predicate, raw_value,
			                    valid_from_precision, valid_to_precision, temporal_basis,
			                    evidence_locator, parser_version, mapping_version, normalization_version)
			select gen_random_uuid(), id, 'attribute', 'name', '"Alex"', 'unknown', 'unknown', 'unknown',
			       '{"csv_file":"nodes-officers.csv","csv_row":42}', 'parser/1', 'mapper/1', 'normalizer/1'
			from inserted
		`, testRunID, oldID, newID, newestID, otherID); err != nil {
			t.Fatal(err)
		}

		id := uuid.MustParse(testInvestigationID)
		snapshot, err := readInvestigationStatus(ctx, tx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		summary := snapshot.Summarize()
		if len(summary.Sources) != 1 || summary.Sources[0].RecordCount != 3 ||
			snapshot.PendingOfficerRecordID == nil || *snapshot.PendingOfficerRecordID != newestID {
			t.Fatalf("unexpected discovery status: %+v / %+v", snapshot, summary)
		}
		records, err := listInvestigationSourceRecords(ctx, tx, id, "icij", nil)
		if err != nil || len(records) != 3 {
			t.Fatalf("unexpected source records: %+v, %v", records, err)
		}
		visible := make(map[uuid.UUID]bool)
		for _, record := range records {
			visible[record.ID] = true
		}
		if !visible[newestID] || !visible[otherID] || visible[oldID] || visible[newID] {
			t.Fatalf("wrong visible source records: %+v", records)
		}
		var archived int
		if err := tx.QueryRow(ctx, "select count(*) from claims where subject_source_record_id in ($1, $2)", oldID, newID).Scan(&archived); err != nil || archived != 2 {
			t.Fatalf("older evidence must remain available: count %d, error %v", archived, err)
		}
	})
}

func TestStatusKeepsErrorTimeWhenRetryIsQueued(t *testing.T) {
	withMigrationTx(t, func(ctx context.Context, tx pgx.Tx) {
		seedJob(t, ctx, tx)
		store := newTransactionalStore(tx)
		schedule := func() {
			t.Helper()
			if err := store.ScheduleRetry(ctx, testJobID, time.Now().Add(time.Minute), "SOURCE_TIMEOUT", "private diagnostic"); err != nil {
				t.Fatal(err)
			}
		}
		errorTime := func() time.Time {
			t.Helper()
			snapshot, err := readInvestigationStatus(ctx, tx, uuid.MustParse(testInvestigationID), nil)
			if err != nil || len(snapshot.Jobs) != 1 || snapshot.Jobs[0].ErrorAt == nil {
				t.Fatalf("missing error time: %+v, %v", snapshot, err)
			}
			return *snapshot.Jobs[0].ErrorAt
		}

		schedule()
		firstError := errorTime()
		if _, err := tx.Exec(ctx, `
			update source_jobs set status = 'pending', attempt_no = 2, next_attempt_at = null where id = $1;
		`, testJobID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "update source_jobs set status = 'queued' where id = $1", testJobID); err != nil {
			t.Fatal(err)
		}
		if got := errorTime(); !got.Equal(firstError) {
			t.Fatalf("queued retry changed the previous error time from %v to %v", firstError, got)
		}
		schedule()
		if got := errorTime(); !got.After(firstError) {
			t.Fatalf("new failure with the same error code did not update the time: %v after %v", got, firstError)
		}
	})
}

func assertStatusIndexPaths(t *testing.T, ctx context.Context, tx pgx.Tx, id uuid.UUID) {
	t.Helper()
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, "explain (costs off) "+investigationStatusSQL, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	for _, index := range []string{
		"investigations_pkey", "idx_source_jobs_investigation",
		"source_job_results_source_job_id_attempt_no_key", "idx_processing_runs_result",
		"source_records_processing_run_id_local_ref_key", "idx_match_reviews_source_record", "idx_match_decisions_review",
	} {
		if !strings.Contains(plan, index) {
			t.Errorf("missing index path %s:\n%s", index, plan)
		}
	}
}
