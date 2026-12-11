package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/contractjson"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/maperrors"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/utils"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func (h *Handler) ListInvestigationSourceRecords(c *gin.Context, id generated.InvestigationID, params generated.ListInvestigationSourceRecordsParams) {
	if h.sourceRecords == nil {
		h.notImplemented(c)
		return
	}
	if !strings.EqualFold(c.Param("investigation_id"), id.String()) ||
		strings.TrimSpace(params.SourceCode) == "" || utf8.RuneCountInString(params.SourceCode) > 128 {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	records, err := h.sourceRecords.ListSourceRecords(c.Request.Context(), id, params.SourceCode, params.Cursor)
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	size := min(len(records), investigations.SourceRecordPageSize)
	dto := generated.InvestigationSourceRecordPage{Items: make([]generated.InvestigationSourceRecord, 0, size)}
	for _, record := range records[:size] {
		var confirmedType *generated.OfficerEntityType
		if record.ConfirmedOfficerType != nil {
			value := generated.OfficerEntityType(*record.ConfirmedOfficerType)
			confirmedType = &value
		}
		dto.Items = append(dto.Items, generated.InvestigationSourceRecord{
			Id: record.ID, SourceCode: params.SourceCode, RecordType: record.Type,
			Purpose:     generated.InvestigationSourceRecordPurpose(record.Purpose),
			DisplayName: record.Name, ExternalIdPreview: record.ExternalIDPreview,
			EvidenceClaimId: record.EvidenceClaimID, ReviewId: record.ReviewID, EntityId: record.EntityID,
			ConfirmedOfficerType: confirmedType,
		})
	}
	if len(records) > size {
		dto.NextCursor = &records[size-1].ID
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, dto)
}

func (h *Handler) ConfirmOfficerType(c *gin.Context, investigationID generated.InvestigationID, recordID uuid.UUID, _ generated.ConfirmOfficerTypeParams) {
	if h.officerTypeConfirmer == nil {
		h.notImplemented(c)
		return
	}
	var body generated.ConfirmOfficerTypeJSONRequestBody
	if !strings.EqualFold(c.Param("investigation_id"), investigationID.String()) ||
		!strings.EqualFold(c.Param("record_id"), recordID.String()) ||
		requireJSONContentType(c.GetHeader("Content-Type")) != nil {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	if err != nil {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	canonical, err := contractjson.Canonicalize(raw)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(canonical, &fields) != nil || len(fields) != 2 ||
		json.Unmarshal(fields["entity_type"], &body.EntityType) != nil ||
		json.Unmarshal(fields["reason"], &body.Reason) != nil || !body.EntityType.Valid() {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if reason == "" || utf8.RuneCountInString(body.Reason) > 1000 || strings.ContainsRune(reason, 0) {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	err = h.officerTypeConfirmer.ConfirmOfficerType(c.Request.Context(), investigationID, recordID, string(body.EntityType), reason)
	if errors.Is(err, investigations.ErrOfficerTypeConflict) {
		utils.WriteProblem(c, http.StatusConflict, "OFFICER_TYPE_CONFLICT",
			"Officer type conflict", "The type is already confirmed or the investigation is closed.")
		return
	}
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
