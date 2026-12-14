package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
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
	"golang.org/x/net/idna"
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
			SourceActive:         record.SourceActive,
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
	confirmation, err := parseOfficerTypeConfirmation(raw)
	if err != nil {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	err = h.officerTypeConfirmer.ConfirmOfficerType(c.Request.Context(), investigationID, recordID, confirmation)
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

var officerBasisURLPattern = regexp.MustCompile(`^https://([A-Za-z0-9-]+\.)+[A-Za-z][A-Za-z0-9-]*\.?(:([0-9]{1,4}|[0-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?([/?#]([A-Za-z0-9._~!$&'()*+,;=:@/?#-]|%[0-9A-Fa-f]{2})*)?$`)
var officerBasisDomain = idna.New(idna.MapForLookup(), idna.CheckHyphens(false), idna.BidiRule())

func parseOfficerTypeConfirmation(raw []byte) (investigations.OfficerTypeConfirmation, error) {
	var confirmation investigations.OfficerTypeConfirmation
	canonical, err := contractjson.Canonicalize(raw)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(canonical, &fields) != nil {
		return confirmation, apperrors.ErrInvalidInput
	}
	var entityType generated.OfficerEntityType
	if json.Unmarshal(fields["entity_type"], &entityType) != nil || !entityType.Valid() {
		return confirmation, apperrors.ErrInvalidInput
	}
	confirmation.EntityType = string(entityType)
	for key, rawValue := range fields {
		if key == "entity_type" {
			continue
		}
		var value string
		if json.Unmarshal(rawValue, &value) != nil || value == "" || strings.ContainsRune(value, 0) {
			return confirmation, apperrors.ErrInvalidInput
		}
		switch key {
		case "reason":
			reason := strings.TrimSpace(value)
			if reason == "" || utf8.RuneCountInString(value) > 1000 {
				return confirmation, apperrors.ErrInvalidInput
			}
			confirmation.Reason = &reason
		case "basis_claim_id":
			id, parseErr := uuid.Parse(value)
			if parseErr != nil || !strings.EqualFold(value, id.String()) {
				return confirmation, apperrors.ErrInvalidInput
			}
			confirmation.ClaimID = &id
		case "basis_url":
			parsed, parseErr := url.Parse(value)
			if parseErr != nil || !officerBasisURLPattern.MatchString(value) ||
				len(value) > 2000 || strings.Count(value, "#") > 1 ||
				parsed.Hostname() == "" || parsed.User != nil {
				return confirmation, apperrors.ErrInvalidInput
			}
			if _, err := officerBasisDomain.ToASCII(parsed.Hostname()); err != nil {
				return confirmation, apperrors.ErrInvalidInput
			}
			confirmation.URL = &value
		default:
			return confirmation, apperrors.ErrInvalidInput
		}
	}
	if (confirmation.ClaimID != nil && confirmation.URL != nil) ||
		(confirmation.ClaimID == nil && confirmation.URL == nil && confirmation.Reason == nil) {
		return confirmation, apperrors.ErrInvalidInput
	}
	return confirmation, nil
}
