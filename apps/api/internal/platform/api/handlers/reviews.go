package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/maperrors"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func (h *Handler) ListInvestigationReviews(
	c *gin.Context,
	id generated.InvestigationID,
	params generated.ListInvestigationReviewsParams,
) {
	if h.reviews == nil {
		h.notImplemented(c)
		return
	}
	query := investigations.ReviewPageQuery{Limit: 50}
	if params.Limit != nil {
		query.Limit = *params.Limit
	}
	if !strings.EqualFold(c.Param("investigation_id"), id.String()) || query.Limit < 1 || query.Limit > 100 {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	if params.Status != nil {
		if !params.Status.Valid() {
			maperrors.HandleError(c, apperrors.ErrInvalidInput)
			return
		}
		query.Status = string(*params.Status)
	}
	if params.Cursor != nil {
		cursor, err := uuid.Parse(*params.Cursor)
		if err != nil || cursor.String() != *params.Cursor {
			maperrors.HandleError(c, apperrors.ErrInvalidInput)
			return
		}
		query.After = &cursor
	}
	body, err := h.reviews.ListReviews(c.Request.Context(), id, query)
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/json", body)
}

func (h *Handler) GetReview(c *gin.Context, id generated.ReviewID, _ generated.GetReviewParams) {
	if h.reviews == nil {
		h.notImplemented(c)
		return
	}
	if !strings.EqualFold(c.Param("review_id"), id.String()) {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	body, err := h.reviews.ReadReview(c.Request.Context(), id)
	if errors.Is(err, investigations.ErrReviewNotFound) {
		err = apperrors.ErrNotFound
	}
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/json", body)
}

func (h *Handler) ListReviewHistory(c *gin.Context, id generated.ReviewID, params generated.ListReviewHistoryParams) {
	if h.reviews == nil {
		h.notImplemented(c)
		return
	}
	writeReviewContextPage(c, id, params.Cursor, h.reviews.ReadReviewHistory)
}

func (h *Handler) ListReviewRelatedEvidence(c *gin.Context, id generated.ReviewID, params generated.ListReviewRelatedEvidenceParams) {
	if h.reviews == nil {
		h.notImplemented(c)
		return
	}
	writeReviewContextPage(c, id, params.Cursor, h.reviews.ReadReviewRelatedEvidence)
}

func writeReviewContextPage(
	c *gin.Context,
	id uuid.UUID,
	cursor *uuid.UUID,
	read func(context.Context, uuid.UUID, *uuid.UUID) ([]byte, error),
) {
	if !strings.EqualFold(c.Param("review_id"), id.String()) ||
		(cursor != nil && !strings.EqualFold(c.Query("cursor"), cursor.String())) {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	body, err := read(c.Request.Context(), id, cursor)
	if errors.Is(err, investigations.ErrReviewNotFound) {
		err = apperrors.ErrNotFound
	}
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/json", body)
}
