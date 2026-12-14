package investigations

import (
	"context"
	"errors"
	"time"
)

var (
	ErrReviewNotFound       = errors.New("review not found")
	ErrReviewVersionStale   = errors.New("review version is stale")
	ErrReviewAlreadyDecided = errors.New("review is not open")
	ErrReviewNotDecided     = errors.New("review is not decided")
	ErrReviewSourceInactive = errors.New("review source run is inactive")
	ErrDecisionInvalid      = errors.New("review decision is invalid")
	ErrInvestigationClosed  = errors.New("investigation is not running")
	ErrIdempotencyConflict  = errors.New("idempotency key was used with a different request")
	ErrIdempotencyProgress  = errors.New("idempotency key is in progress")
)

type ReviewDecisionCommand struct {
	ReviewID        string
	IdempotencyKey  string
	RequestHash     string
	ExpectedVersion int64
	Decision        string
	CandidateID     *string
	Reason          *string
}

type ReviewDecisionStore interface {
	DecideReview(context.Context, ReviewDecisionCommand) ([]byte, error)
}

type EnrichmentCommand struct {
	InvestigationID string
	JobID           string
	OutboxID        string
	RootCommandID   string
	CausationID     string
	SourceCode      string
	Subject         Subject
	Limits          Limits
	Now             time.Time
}

type EnrichmentFactory interface {
	PrepareEnrichment(EnrichmentCommand) (OutboxMessage, error)
}
