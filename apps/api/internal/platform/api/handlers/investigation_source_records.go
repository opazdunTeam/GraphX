package handlers

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/maperrors"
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
		dto.Items = append(dto.Items, generated.InvestigationSourceRecord{
			Id: record.ID, SourceCode: params.SourceCode, RecordType: record.Type,
			Purpose:     generated.InvestigationSourceRecordPurpose(record.Purpose),
			DisplayName: record.Name, ExternalIdPreview: record.ExternalIDPreview,
			EvidenceClaimId: record.EvidenceClaimID, ReviewId: record.ReviewID, EntityId: record.EntityID,
		})
	}
	if len(records) > size {
		dto.NextCursor = &records[size-1].ID
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, dto)
}
