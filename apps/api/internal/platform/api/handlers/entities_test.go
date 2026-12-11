package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
)

type entityReadFunc func(context.Context, uuid.UUID) (evidence.EntityDetails, error)

func (read entityReadFunc) ReadEntity(ctx context.Context, id uuid.UUID) (evidence.EntityDetails, error) {
	return read(ctx, id)
}

func TestGetEntityReturnsDetailsAndProblem(t *testing.T) {
	id, claimID, failedID := uuid.New(), uuid.New(), uuid.New()
	timestamp := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	date := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	router := gin.New()
	handler := (&Handler{}).WithEntities(entityReadFunc(func(_ context.Context, requested uuid.UUID) (evidence.EntityDetails, error) {
		if requested == failedID {
			return evidence.EntityDetails{}, errors.New("database unavailable")
		}
		if requested != id {
			return evidence.EntityDetails{}, evidence.ErrEntityNotFound
		}
		return evidence.EntityDetails{
			ID: id, Type: "person", Status: "active", DisplayName: "Ada Fixture", CreatedAt: timestamp, UpdatedAt: timestamp,
			Names: json.RawMessage("[]"), Identifiers: json.RawMessage("[]"),
			Attributes: []evidence.EntityAttribute{{
				ClaimID: claimID, Predicate: "number", SourceCode: "fixture",
				Value: json.RawMessage("0.1234567890123456789"),
				Temporal: evidence.Temporal{
					ValidFrom: &date, ValidFromPrecision: "month", ValidToPrecision: "unknown", TemporalBasis: "explicit",
				},
			}},
		}, nil
	}))
	generated.RegisterHandlers(router, handler)

	result := httptest.NewRecorder()
	router.ServeHTTP(result, httptest.NewRequest(http.MethodGet, "/entities/"+id.String(), nil))
	var dto generated.EntityDetails
	err := json.Unmarshal(result.Body.Bytes(), &dto)
	if result.Code != http.StatusOK || err != nil || dto.Id != id || dto.Names == nil ||
		dto.Identifiers == nil || len(dto.Attributes) != 1 {
		t.Fatalf("entity response = %d %s (decode: %v)", result.Code, result.Body, err)
	}
	attr := dto.Attributes[0]
	if attr.EvidenceUrl != "/api/v1/claims/"+claimID.String()+"/evidence" ||
		attr.Temporal.ValidFrom == nil || !attr.Temporal.ValidFrom.Time.Equal(date) ||
		attr.Temporal.ValidFromPrecision != "month" || attr.Temporal.ValidTo != nil {
		t.Fatalf("entity attribute = %#v", attr)
	}
	var wire struct {
		Attributes []struct{ Value json.RawMessage }
	}
	if err := json.Unmarshal(result.Body.Bytes(), &wire); err != nil || string(wire.Attributes[0].Value) != "0.1234567890123456789" {
		t.Fatalf("response must preserve the numeric value: %s (%v)", result.Body, err)
	}

	for _, test := range []struct {
		id     uuid.UUID
		status int
		code   string
	}{
		{id: uuid.New(), status: http.StatusNotFound, code: "ENTITY_NOT_FOUND"},
		{id: failedID, status: http.StatusInternalServerError, code: "INTERNAL_ERROR"},
	} {
		result = httptest.NewRecorder()
		router.ServeHTTP(result, httptest.NewRequest(http.MethodGet, "/entities/"+test.id.String(), nil))
		var problem generated.Problem
		err = json.Unmarshal(result.Body.Bytes(), &problem)
		if result.Code != test.status || err != nil || problem.Code != test.code {
			t.Fatalf("entity problem = %d %s (decode: %v), want %d %s", result.Code, result.Body, err, test.status, test.code)
		}
	}
}
