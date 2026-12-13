package analysis

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
)

type TimelineReader interface {
	ReadTimeline(context.Context, uuid.UUID, *TimelineCursor, int) (Timeline, error)
}

type Timeline struct {
	Version int
	Items   []TimelineItem
}

type TimelineCursor struct {
	Day     *int32
	ClaimID uuid.UUID
}

type TimelineItem struct {
	Kind, Title        string
	Subject            Entity
	RelatedEntity      *Entity
	Temporal           evidence.Temporal
	EventDate          *time.Time
	EventDatePrecision string
	Evidence           Evidence
	SortDay            *int32
}
