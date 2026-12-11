package investigations

import (
	"context"

	"github.com/google/uuid"
)

type ReviewPageQuery struct {
	After  *uuid.UUID
	Status string
	Limit  int
}

type ReviewReader interface {
	ListReviews(context.Context, uuid.UUID, ReviewPageQuery) ([]byte, error)
	ReadReview(context.Context, uuid.UUID) ([]byte, error)
}
