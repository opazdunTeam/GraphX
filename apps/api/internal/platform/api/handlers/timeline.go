package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/opazdunTeam/GraphX/apps/api/internal/analysis"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/maperrors"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func (h *Handler) WithTimeline(reader analysis.TimelineReader) *Handler {
	h.timeline = reader
	return h
}

func (h *Handler) GetInvestigationTimeline(c *gin.Context, id generated.InvestigationID, params generated.GetInvestigationTimelineParams) {
	if h.timeline == nil {
		h.notImplemented(c)
		return
	}
	limit := analysis.DefaultLimit
	if params.Limit != nil {
		limit = *params.Limit
	}
	if !validGraphRequest(c, "investigation_id", id) || limit < 1 || limit > analysis.MaxLimit {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	cursor, err := parseTimelineCursor(params.Cursor)
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	timeline, err := h.timeline.ReadTimeline(c.Request.Context(), id, cursor, limit+1)
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	dto := generated.InvestigationTimeline{
		InvestigationId: id,
		StateVersion:    timeline.Version,
		Items:           make([]generated.TimelineItem, 0, len(timeline.Items)),
	}
	if len(timeline.Items) > limit {
		timeline.Items = timeline.Items[:limit]
		last := timeline.Items[limit-1]
		day := ""
		if last.SortDay != nil {
			day = strconv.FormatInt(int64(*last.SortDay), 10)
		}
		next := day + ":" + last.Evidence.ClaimID.String()
		dto.NextCursor = &next
	}
	for _, item := range timeline.Items {
		result := generated.TimelineItem{
			Key: item.Evidence.ClaimID.String(), Kind: generated.TimelineItemKind(item.Kind), Title: item.Title,
			Subject: graphEntity(item.Subject), Temporal: temporalSpan(item.Temporal),
			EventDatePrecision: generated.DatePrecision(item.EventDatePrecision),
			Evidence:           evidenceSummaries([]analysis.Evidence{item.Evidence}),
		}
		if item.EventDate != nil {
			result.EventDate = &openapi_types.Date{Time: *item.EventDate}
		}
		if item.RelatedEntity != nil {
			related := graphEntity(*item.RelatedEntity)
			result.RelatedEntity = &related
		}
		dto.Items = append(dto.Items, result)
	}
	c.JSON(http.StatusOK, dto)
}

func parseTimelineCursor(raw *string) (*analysis.TimelineCursor, error) {
	if raw == nil {
		return nil, nil
	}
	day, id, found := strings.Cut(*raw, ":")
	claimID, err := uuid.Parse(id)
	if !found || err != nil || claimID.String() != id {
		return nil, apperrors.ErrInvalidInput
	}
	cursor := &analysis.TimelineCursor{ClaimID: claimID}
	if day != "" {
		value, err := strconv.ParseInt(day, 10, 32)
		if err != nil || strconv.FormatInt(value, 10) != day {
			return nil, apperrors.ErrInvalidInput
		}
		days := int32(value)
		cursor.Day = &days
	}
	return cursor, nil
}
