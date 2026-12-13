package handlers

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/opazdunTeam/GraphX/apps/api/internal/analysis"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/utils"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/config"
)

type readinessChecker interface {
	Ping(context.Context) error
}

type sourceCatalogReader interface {
	ListSources(context.Context) ([]investigations.CatalogSource, error)
}

type artifactContentReader interface {
	Read(context.Context, string, int64, string) (io.ReadCloser, error)
}

type Handler struct {
	readiness            readinessChecker
	readinessTimeout     time.Duration
	investigation        config.Investigation
	create               investigations.CreateUseCase
	sources              sourceCatalogReader
	status               investigations.StatusReader
	sourceRecords        investigations.SourceRecordReader
	officerTypeConfirmer investigations.OfficerTypeConfirmer
	reviewDecisions      investigations.ReviewDecisionStore
	reviews              investigations.ReviewReader
	evidence             evidence.Reader
	entities             evidence.EntityReader
	graph                analysis.Reader
	timeline             analysis.TimelineReader
	artifacts            artifactContentReader
	artifactReadTimeout  time.Duration
	artifactWriteTimeout time.Duration
}

func New(
	readiness readinessChecker,
	readinessTimeout time.Duration,
	investigation config.Investigation,
	sources sourceCatalogReader,
	status investigations.StatusReader,
	evidenceReader evidence.Reader,
	artifactReader artifactContentReader,
	creators ...investigations.CreateUseCase,
) *Handler {
	handler := &Handler{
		readiness:        readiness,
		readinessTimeout: readinessTimeout,
		investigation:    investigation,
		sources:          sources,
		status:           status,
		evidence:         evidenceReader,
		artifacts:        artifactReader,
	}
	if len(creators) > 0 {
		handler.create = creators[0]
	}
	return handler
}

func (h *Handler) WithReviewDecisions(store investigations.ReviewDecisionStore) *Handler {
	h.reviewDecisions = store
	return h
}

func (h *Handler) WithReviews(reader investigations.ReviewReader) *Handler {
	h.reviews = reader
	return h
}

func (h *Handler) WithEntities(reader evidence.EntityReader) *Handler {
	h.entities = reader
	return h
}

func (h *Handler) WithSourceRecords(reader investigations.SourceRecordReader) *Handler {
	h.sourceRecords = reader
	return h
}

func (h *Handler) WithOfficerTypeConfirmation(confirmer investigations.OfficerTypeConfirmer) *Handler {
	h.officerTypeConfirmer = confirmer
	return h
}

func (h *Handler) WithArtifactTimeouts(read, write time.Duration) *Handler {
	h.artifactReadTimeout = read
	h.artifactWriteTimeout = write
	return h
}

func (h *Handler) Liveness(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *Handler) Readiness(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), h.readinessTimeout)
	defer cancel()

	if err := h.readiness.Ping(ctx); err != nil {
		utils.WriteProblem(
			c,
			http.StatusServiceUnavailable,
			"SERVICE_UNAVAILABLE",
			"Service unavailable",
			"A required dependency is not ready.",
		)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status": "ready",
		"checks": gin.H{"postgres": "ready"},
	})
}
