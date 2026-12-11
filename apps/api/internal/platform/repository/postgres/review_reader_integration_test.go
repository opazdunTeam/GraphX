//go:build integration

package postgres

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func TestReadReviewAndPageByInvestigation(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)
	name := "Review Reader " + uuid.NewString()
	investigationID, otherID := uuid.New(), uuid.New()
	seedDecisionTestInvestigation(t, ctx, pool, investigationID.String(), name)
	seedDecisionTestInvestigation(t, ctx, pool, otherID.String(), name)
	for _, owner := range []uuid.UUID{investigationID, otherID, investigationID} {
		jobID := uuid.NewString()
		seedSourceResultJob(t, ctx, pool, jobID, owner.String(), jobID)
		result := testSourceResultWithNameAndIdentifier(jobID, owner.String(), name, "registry", "0012")
		result.Claims[0].RawValue = "\x01"
		result.Claims[1].Qualifiers["jurisdiction"] = "GB"
		result.Claims[1].NormalizedValue = "12"
		numericIdentifier := result.Claims[1]
		numericIdentifier.Predicate = "identifier:tax"
		numericIdentifier.Qualifiers = map[string]any{}
		numericIdentifier.RawValue = json.Number("9007199254740993")
		numericIdentifier.NormalizedValue = nil
		result.Claims = append(result.Claims, numericIdentifier)
		normalizedIdentifier := numericIdentifier
		normalizedIdentifier.Predicate = "identifier:account"
		normalizedIdentifier.RawValue = "\u0085"
		normalizedIdentifier.NormalizedValue = "0007"
		result.Claims = append(result.Claims, normalizedIdentifier)
		if _, err := store.ApplySourceResult(ctx, "review-reader-test", result); err != nil {
			t.Fatal(err)
		}
	}

	readPage := func(query investigations.ReviewPageQuery) generated.ReviewPage {
		t.Helper()
		body, err := store.ListReviews(ctx, investigationID, query)
		if err != nil {
			t.Fatal(err)
		}
		var page generated.ReviewPage
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatal(err)
		}
		for _, item := range wire.Items {
			var source map[string]json.RawMessage
			if err := json.Unmarshal(item["source_record"], &source); err != nil {
				t.Fatal(err)
			}
			if item["candidates"] != nil || source["attributes"] != nil {
				t.Fatalf("detail fields found in summary: %s", body)
			}
		}
		return page
	}
	query := investigations.ReviewPageQuery{Limit: 1, Status: "open"}
	first := readPage(query)
	if len(first.Items) != 1 || first.NextCursor == nil || *first.NextCursor != first.Items[0].Id.String() {
		t.Fatalf("first page = %#v", first)
	}
	after := first.Items[0].Id
	query.After = &after
	second := readPage(query)
	if len(second.Items) != 1 || second.NextCursor != nil || second.Items[0].Id == after {
		t.Fatalf("second page = %#v", second)
	}
	for _, row := range []generated.ReviewSummary{first.Items[0], second.Items[0]} {
		body, err := store.ReadReview(ctx, row.Id)
		if err != nil {
			t.Fatal(err)
		}
		var detail generated.MatchReview
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Id != row.Id || detail.InvestigationId != investigationID || row.InvestigationId != investigationID ||
			detail.SourceRecord.DisplayName == nil || *detail.SourceRecord.DisplayName != name ||
			row.SourceRecord.DisplayName == nil || *row.SourceRecord.DisplayName != *detail.SourceRecord.DisplayName ||
			row.SourceRecord.SourceCode != "fixture" || row.Status != generated.Open ||
			detail.LockVersion != row.LockVersion || detail.Decision != nil || len(detail.Candidates) != row.CandidateCount {
			t.Fatalf("inconsistent summary and detail: %#v %s", row, body)
		}
		var identifier, numericIdentifier, normalizedIdentifier *generated.ReviewAttribute
		for i := range detail.SourceRecord.Attributes {
			switch detail.SourceRecord.Attributes[i].Predicate {
			case "identifier":
				identifier = &detail.SourceRecord.Attributes[i]
			case "identifier:tax":
				numericIdentifier = &detail.SourceRecord.Attributes[i]
			case "identifier:account":
				normalizedIdentifier = &detail.SourceRecord.Attributes[i]
			}
		}
		if identifier == nil || identifier.IdentifierType == nil || *identifier.IdentifierType != "registry" ||
			identifier.Jurisdiction == nil || *identifier.Jurisdiction != "GB" || identifier.RawValue != "0012" ||
			identifier.NormalizedValue != "12" || identifier.EvidenceUrl != "/api/v1/claims/"+identifier.ClaimId.String()+"/evidence" {
			t.Fatalf("wrong identifier or evidence: %#v", identifier)
		}
		if numericIdentifier == nil || numericIdentifier.DisplayValue == nil ||
			*numericIdentifier.DisplayValue != "9007199254740993" ||
			numericIdentifier.IdentifierType == nil || *numericIdentifier.IdentifierType != "tax" {
			t.Fatalf("wrong display value or identifier type: %#v", numericIdentifier)
		}
		if normalizedIdentifier == nil || normalizedIdentifier.RawValue != "\u0085" ||
			normalizedIdentifier.DisplayValue == nil || *normalizedIdentifier.DisplayValue != "0007" {
			t.Fatalf("blank raw value must fall back to the normalized value: %#v", normalizedIdentifier)
		}
	}
	empty := readPage(investigations.ReviewPageQuery{Limit: 1, Status: "decided"})
	if empty.Items == nil || len(empty.Items) != 0 || empty.NextCursor != nil {
		t.Fatalf("empty page = %#v", empty)
	}
	if _, err := store.ListReviews(ctx, uuid.New(), query); !errors.Is(err, apperrors.ErrNotFound) {
		t.Fatalf("unknown investigation: %v", err)
	}
	if _, err := store.ReadReview(ctx, uuid.New()); !errors.Is(err, investigations.ErrReviewNotFound) {
		t.Fatalf("unknown review: %v", err)
	}
	body, err := store.DecideReview(ctx, investigations.ReviewDecisionCommand{
		ReviewID:        first.Items[0].Id.String(),
		IdempotencyKey:  uuid.NewString(),
		RequestHash:     strings.Repeat("a", 64),
		ExpectedVersion: int64(first.Items[0].LockVersion),
		Decision:        "none_of_above",
	})
	if err != nil {
		t.Fatal(err)
	}
	var decision generated.ReviewDecisionResult
	if err := json.Unmarshal(body, &decision); err != nil {
		t.Fatal(err)
	}
	var entityName string
	if err := pool.QueryRow(ctx, "select display_name from entities where id = $1", decision.ResolvedEntityId).Scan(&entityName); err != nil {
		t.Fatal(err)
	}
	if entityName != strings.ToLower(name) {
		t.Fatalf("resolved entity name %q must use the normalized name claim", entityName)
	}
}
