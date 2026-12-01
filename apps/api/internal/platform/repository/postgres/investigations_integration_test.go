//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
)

type testInvestigationOutboxFactory struct{}

func (testInvestigationOutboxFactory) PrepareSourceCollect(
	investigationID, jobID, outboxID, sourceCode string,
	command investigations.CreateCommand,
	_ time.Time,
) (investigations.OutboxMessage, error) {
	return sourceCollectRequestedOutboxMessage(outboxID, jobID, investigationID, 1), nil
}

func TestInvestigationCreationStoreIsIdempotentAndTransactional(t *testing.T) {
	ctx := context.Background()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)
	store := NewInvestigationStore(pool)

	sources, err := store.ResolveSources(ctx, []string{"fixture"})
	if err != nil {
		t.Fatalf("ResolveSources() error = %v", err)
	}
	name := "  ИВАНОВ   Иван\tИванович "
	rawSubject, err := json.Marshal(map[string]any{
		"subject": map[string]string{
			"type": "person",
			"name": name,
		},
	})
	if err != nil {
		t.Fatalf("marshal raw subject: %v", err)
	}
	command := investigations.CreateCommand{
		IdempotencyKey: "00000000-0000-4000-8000-000000000091",
		RequestHash:    strings.Repeat("a", 64),
		RawSubject:     rawSubject,
		Subject: investigations.Subject{
			Type: "person",
			Name: &name,
		},
		Limits: investigations.Limits{
			Depth:       1,
			EntityLimit: 50,
			Sources:     []string{"fixture"},
		},
	}
	command.InvestigationID = "10000000-0000-4000-8000-000000000091"
	jobID := "20000000-0000-4000-8000-000000000091"
	outboxID := "30000000-0000-4000-8000-000000000091"
	message, err := testInvestigationOutboxFactory{}.PrepareSourceCollect(
		command.InvestigationID, jobID, outboxID, "fixture", command, time.Now().UTC(),
	)
	if err != nil {
		t.Fatalf("prepare initial outbox: %v", err)
	}
	command.InitialJobs = []investigations.InitialJob{{
		JobID:  jobID,
		Source: sources[0],
		Outbox: message,
	}}
	accepted, err := store.Create(ctx, command, sources)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if accepted.StatusURL == "" || accepted.ID == "" {
		t.Fatalf("accepted = %#v, want id and status URL", accepted)
	}

	var status, stage string
	var stateVersion int
	var storedRawSubject, normalizedSubject, limits []byte
	if err := pool.QueryRow(ctx, `
		select status, stage, state_version, raw_subject::text,
			normalized_subject::text, limits::text
		from investigations where id = $1
	`, accepted.ID).Scan(&status, &stage, &stateVersion, &storedRawSubject, &normalizedSubject, &limits); err != nil {
		t.Fatalf("read investigation: %v", err)
	}
	if status != "running" || stage != "subject_discovery" || stateVersion != 1 {
		t.Fatalf("investigation state = %s/%s/%d, want running/subject_discovery/1", status, stage, stateVersion)
	}
	if len(storedRawSubject) == 0 || len(normalizedSubject) == 0 || len(limits) == 0 {
		t.Fatal("investigation subject or limits were not stored")
	}
	var storedRaw struct {
		Subject struct {
			Name string `json:"name"`
		} `json:"subject"`
	}
	if err := json.Unmarshal(storedRawSubject, &storedRaw); err != nil {
		t.Fatalf("decode stored raw subject: %v", err)
	}
	if storedRaw.Subject.Name != name {
		t.Fatalf("stored raw name = %q, want unchanged %q", storedRaw.Subject.Name, name)
	}
	var storedNormalized struct {
		Name                 string `json:"name"`
		NormalizationVersion string `json:"normalization_version"`
	}
	if err := json.Unmarshal(normalizedSubject, &storedNormalized); err != nil {
		t.Fatalf("decode stored normalized subject: %v", err)
	}
	if storedNormalized.Name != "иванов иван иванович" {
		t.Fatalf("stored normalized name = %q, want %q",
			storedNormalized.Name, "иванов иван иванович")
	}
	if storedNormalized.NormalizationVersion != investigations.SubjectNameNormalizationVersion {
		t.Fatalf("stored normalization version = %q, want %q",
			storedNormalized.NormalizationVersion, investigations.SubjectNameNormalizationVersion)
	}

	var jobs, outboxes, idem int
	var storedOperation, payloadOperation string
	if err := pool.QueryRow(ctx, `
		select
			(select count(*) from source_jobs where investigation_id = $1),
			(select count(*) from outbox_messages where aggregate_id in
				(select id from source_jobs where investigation_id = $1)),
			(select count(*) from api_idempotency_keys
				where scope = 'investigation' and idempotency_key = $2),
			(select operation from source_jobs where investigation_id = $1),
			(select payload->'payload'->>'operation' from outbox_messages
				where aggregate_id in
					(select id from source_jobs where investigation_id = $1))
	`, accepted.ID, command.IdempotencyKey).Scan(
		&jobs, &outboxes, &idem, &storedOperation, &payloadOperation,
	); err != nil {
		t.Fatalf("count creation records: %v", err)
	}
	if jobs != 1 || outboxes != 1 || idem != 1 {
		t.Fatalf("creation records = jobs %d outboxes %d idem %d, want 1/1/1", jobs, outboxes, idem)
	}
	if storedOperation != "search_subject" || payloadOperation != storedOperation {
		t.Fatalf("stored source operation = %q and payload operation = %q, want both search_subject",
			storedOperation, payloadOperation)
	}

	replayed, err := store.Create(ctx, command, sources)
	if err != nil {
		t.Fatalf("Create(replay) error = %v", err)
	}
	if replayed != accepted {
		t.Fatalf("replayed = %#v, want %#v", replayed, accepted)
	}

	conflictCommand := command
	conflictCommand.RequestHash = strings.Repeat("b", 64)
	conflictCommand.Limits.Sources = []string{"unknown-source"}
	creator, err := investigations.NewCreator(store, testInvestigationOutboxFactory{})
	if err != nil {
		t.Fatalf("NewCreator() error = %v", err)
	}
	if _, err := creator.Create(ctx, conflictCommand); err == nil {
		t.Fatal("creator.Create(different hash/unknown source) error = nil, want conflict")
	} else {
		var conflict *investigations.IdempotencyConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("creator.Create(different hash/unknown source) error = %v, want conflict", err)
		}
	}

	conflictCommand.RequestHash = strings.Repeat("c", 64)
	conflictCommand.Limits.Sources = []string{"fixture"}
	conflictCommand.InvestigationID = command.InvestigationID
	conflictCommand.InitialJobs = command.InitialJobs
	if _, err := store.Create(ctx, conflictCommand, sources); err == nil {
		t.Fatal("Create(different hash) error = nil, want conflict")
	} else {
		var conflict *investigations.IdempotencyConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("Create(different hash) error = %v, want conflict", err)
		}
	}

	var investigationCount int
	if err := pool.QueryRow(ctx, "select count(*) from investigations").Scan(&investigationCount); err != nil {
		t.Fatalf("count investigations: %v", err)
	}
	if investigationCount < 1 {
		t.Fatal("investigation was not created")
	}

	concurrentCommand := command
	concurrentCommand.IdempotencyKey = "00000000-0000-4000-8000-000000000092"
	var group sync.WaitGroup
	results := make(chan investigations.Accepted, 8)
	errorsFound := make(chan error, 8)
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := creator.Create(ctx, concurrentCommand)
			if err != nil {
				errorsFound <- err
				return
			}
			results <- result
		}()
	}
	group.Wait()
	close(results)
	close(errorsFound)
	for err := range errorsFound {
		t.Errorf("concurrent Create() error = %v", err)
	}
	var first investigations.Accepted
	for result := range results {
		if first.ID == "" {
			first = result
		} else if result != first {
			t.Errorf("concurrent result = %#v, want %#v", result, first)
		}
	}

	rollbackCommand := command
	rollbackCommand.IdempotencyKey = "00000000-0000-4000-8000-000000000093"
	rollbackCommand.InvestigationID = "10000000-0000-4000-8000-000000000093"
	rollbackCommand.InitialJobs = append([]investigations.InitialJob(nil), command.InitialJobs...)
	rollbackCommand.InitialJobs[0].JobID = "20000000-0000-4000-8000-000000000093"
	if _, err := store.Create(ctx, rollbackCommand, sources); err == nil {
		t.Fatal("Create(mismatched prepared job) succeeded")
	}
	var residualRows int
	if err := pool.QueryRow(ctx, `
		select (select count(*) from investigations where id = $1)
		+ (select count(*) from api_idempotency_keys where scope = 'investigation' and idempotency_key = $2)
	`, rollbackCommand.InvestigationID, rollbackCommand.IdempotencyKey).Scan(&residualRows); err != nil {
		t.Fatal(err)
	}
	if residualRows != 0 {
		t.Fatalf("rolled-back rows = %d, want 0", residualRows)
	}
}

func TestInvestigationCreationRejectsUnknownAndDisabledSources(t *testing.T) {
	ctx := context.Background()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)
	store := NewInvestigationStore(pool)

	if _, err := store.ResolveSources(ctx, []string{"unknown-source"}); err == nil {
		t.Fatal("ResolveSources(unknown) error = nil")
	} else {
		var selection *investigations.SourceSelectionError
		if !errors.As(err, &selection) || len(selection.Unknown) != 1 {
			t.Fatalf("ResolveSources(unknown) error = %v", err)
		}
	}

	const disabledCode = "disabled-fixture"
	if _, err := pool.Exec(ctx, `
		insert into sources (id, code, name, mode, enabled)
		values ('90000000-0000-4000-8000-000000000091', $1, 'Disabled Fixture', 'file', false)
		on conflict (code) do update set enabled = false
	`, disabledCode); err != nil {
		t.Fatalf("insert disabled source: %v", err)
	}
	if _, err := store.ResolveSources(ctx, []string{disabledCode}); err == nil {
		t.Fatal("ResolveSources(disabled) error = nil")
	} else {
		var selection *investigations.SourceSelectionError
		if !errors.As(err, &selection) || len(selection.Disabled) != 1 {
			t.Fatalf("ResolveSources(disabled) error = %v", err)
		}
	}
}
