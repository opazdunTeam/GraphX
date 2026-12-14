package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
)

type reviewDecisionStoreStub struct {
	command investigations.ReviewDecisionCommand
	body    []byte
	err     error
}

func (s *reviewDecisionStoreStub) DecideReview(
	_ context.Context,
	command investigations.ReviewDecisionCommand,
) ([]byte, error) {
	s.command = command
	return s.body, s.err
}

func TestBindReviewDecisionRequest(t *testing.T) {
	candidateID := uuid.NewString()
	tests := []struct {
		name          string
		body          string
		wantErr       bool
		wantDecision  string
		wantCandidate bool
		wantVersion   int64
	}{
		{
			name:          "select candidate",
			body:          `{"expected_version":2,"decision":"select_candidate","candidate_id":"` + candidateID + `","reason":null}`,
			wantDecision:  "select_candidate",
			wantCandidate: true,
			wantVersion:   2,
		},
		{
			name:         "none of above",
			body:         `{"expected_version":1,"decision":"none_of_above","candidate_id":null,"reason":"checked"}`,
			wantDecision: "none_of_above",
			wantVersion:  1,
		},
		{
			name:         "exact integral decimal and exponent",
			body:         `{"expected_version":0.200e+2,"decision":"none_of_above","candidate_id":null,"reason":null}`,
			wantDecision: "none_of_above",
			wantVersion:  20,
		},
		{
			name:    "fraction rounded by JCS is not an integer",
			body:    `{"expected_version":1.00000000000000001,"decision":"none_of_above","candidate_id":null,"reason":null}`,
			wantErr: true,
		},
		{
			name:    "exponent cannot bypass safe integer limit",
			body:    `{"expected_version":9.007199254740992e15,"decision":"none_of_above","candidate_id":null,"reason":null}`,
			wantErr: true,
		},
		{
			name:    "selected candidate is required",
			body:    `{"expected_version":1,"decision":"select_candidate","candidate_id":null,"reason":null}`,
			wantErr: true,
		},
		{
			name:    "candidate UUID must use the hyphenated representation",
			body:    `{"expected_version":1,"decision":"select_candidate","candidate_id":"` + strings.ReplaceAll(candidateID, "-", "") + `","reason":null}`,
			wantErr: true,
		},
		{
			name:    "none of above rejects candidate",
			body:    `{"expected_version":1,"decision":"none_of_above","candidate_id":"` + candidateID + `","reason":null}`,
			wantErr: true,
		},
		{
			name:    "unknown fields rejected",
			body:    `{"expected_version":1,"decision":"none_of_above","candidate_id":null,"reason":null,"actor":"system"}`,
			wantErr: true,
		},
		{
			name:    "reason must not be blank",
			body:    `{"expected_version":1,"decision":"none_of_above","candidate_id":null,"reason":"  "}`,
			wantErr: true,
		},
		{
			name:    "reason cannot contain a NUL",
			body:    `{"expected_version":1,"decision":"none_of_above","candidate_id":null,"reason":"a\u0000b"}`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
			c.Request.Header.Set("Content-Type", "application/json")
			got, err := bindReviewDecisionRequest(c, false)
			if (err != nil) != tt.wantErr {
				t.Fatalf("bindReviewDecisionRequest() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if got.Decision != tt.wantDecision || (got.CandidateID != nil) != tt.wantCandidate ||
				got.ExpectedVersion != tt.wantVersion {
				t.Fatalf("decoded decision = %#v", got)
			}
			if len(got.RequestHash) != 64 {
				t.Fatalf("request hash length = %d, want SHA-256 hex", len(got.RequestHash))
			}
		})
	}
}

func TestDecideReviewPassesCommandAndMapsStaleVersion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &reviewDecisionStoreStub{err: investigations.ErrReviewVersionStale}
	handler := &Handler{reviewDecisions: store}
	reviewID, key := uuid.New(), uuid.New()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"expected_version":3,"decision":"none_of_above","candidate_id":null,"reason":null}`,
	))
	c.Request.Header.Set("Content-Type", "application/json")
	handler.DecideReview(c, generated.ReviewID(reviewID), generated.DecideReviewParams{
		IdempotencyKey: generated.IdempotencyKey(key),
	})
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusConflict)
	}
	var problem generated.Problem
	if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem response: %v", err)
	}
	if problem.Code != "STALE_REVIEW_VERSION" {
		t.Fatalf("problem code = %q", problem.Code)
	}
	if store.command.ReviewID != reviewID.String() ||
		store.command.IdempotencyKey != key.String() ||
		store.command.ExpectedVersion != 3 ||
		store.command.Decision != "none_of_above" ||
		store.command.CandidateID != nil {
		t.Fatalf("store command = %#v", store.command)
	}
}

func TestDecideReviewMapsIdempotencyConflict(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &reviewDecisionStoreStub{err: investigations.ErrIdempotencyConflict}
	handler := &Handler{reviewDecisions: store}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"expected_version":1,"decision":"none_of_above","candidate_id":null,"reason":null}`,
	))
	c.Request.Header.Set("Content-Type", "application/json")
	handler.DecideReview(c, generated.ReviewID(uuid.New()), generated.DecideReviewParams{
		IdempotencyKey: generated.IdempotencyKey(uuid.New()),
	})
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("response = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestDecideReviewInternalErrorDoesNotExposeDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &reviewDecisionStoreStub{err: errors.New("database password leaked")}
	handler := &Handler{reviewDecisions: store}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"expected_version":1,"decision":"none_of_above","candidate_id":null,"reason":null}`,
	))
	c.Request.Header.Set("Content-Type", "application/json")
	handler.DecideReview(c, generated.ReviewID(uuid.New()), generated.DecideReviewParams{
		IdempotencyKey: generated.IdempotencyKey(uuid.New()),
	})
	if recorder.Code != http.StatusInternalServerError ||
		strings.Contains(recorder.Body.String(), "password") {
		t.Fatalf("response exposed internal error: %d %s", recorder.Code, recorder.Body.String())
	}
}
