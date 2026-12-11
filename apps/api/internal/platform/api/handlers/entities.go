package handlers

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/utils"
)

func (h *Handler) GetEntity(c *gin.Context, id generated.EntityID, _ generated.GetEntityParams) {
	if h.entities == nil {
		h.notImplemented(c)
		return
	}
	entity, err := h.entities.ReadEntity(c.Request.Context(), uuid.UUID(id))
	if errors.Is(err, evidence.ErrEntityNotFound) {
		utils.WriteProblem(c, http.StatusNotFound, "ENTITY_NOT_FOUND",
			"Entity not found", "The requested entity could not be found.")
		return
	}
	if err == nil {
		var payload []byte
		payload, err = encodeEntity(entity)
		if err == nil {
			c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
			return
		}
	}
	utils.WriteProblem(c, http.StatusInternalServerError, "INTERNAL_ERROR",
		"Internal server error", "The entity details could not be loaded.")
}

func encodeEntity(entity evidence.EntityDetails) ([]byte, error) {
	response := generated.EntityDetails{
		Id: entity.ID, DisplayName: entity.DisplayName, Type: generated.EntityType(entity.Type),
		Status: generated.EntityState(entity.Status), CreatedAt: evidenceTimestamp(entity.CreatedAt),
		UpdatedAt: evidenceTimestamp(entity.UpdatedAt), Attributes: make([]generated.EntityAttribute, 0, len(entity.Attributes)),
	}
	if err := json.Unmarshal(entity.Names, &response.Names); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(entity.Identifiers, &response.Identifiers); err != nil {
		return nil, err
	}
	for _, attribute := range entity.Attributes {
		response.Attributes = append(response.Attributes, generated.EntityAttribute{
			ClaimId: attribute.ClaimID, Predicate: attribute.Predicate, SourceCode: attribute.SourceCode,
			Value: attribute.Value, Temporal: temporalSpan(attribute.Temporal),
			EvidenceUrl: "/api/v1/claims/" + attribute.ClaimID.String() + "/evidence",
		})
	}
	return json.Marshal(response)
}
