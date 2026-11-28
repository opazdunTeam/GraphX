package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/utils"
)

var _ generated.ServerInterface = (*Handler)(nil)

func (*Handler) notImplemented(c *gin.Context) {
	utils.WriteProblem(
		c,
		http.StatusNotImplemented,
		"NOT_IMPLEMENTED",
		"Not implemented",
		"This operation is not implemented yet.",
	)
}

func uuidPointer(id *uuid.UUID) *openapi_types.UUID {
	if id == nil {
		return nil
	}
	value := openapi_types.UUID(*id)
	return &value
}

func writeEvidenceArtifactError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, evidence.ErrArtifactNotFound):
		utils.WriteProblem(c, http.StatusNotFound, "ARTIFACT_NOT_FOUND",
			"Artifact not found", "The requested artifact could not be found.")
	case errors.Is(err, evidence.ErrArtifactCorrupt):
		utils.WriteProblem(c, http.StatusUnprocessableEntity, "ARTIFACT_CORRUPTED",
			"Artifact is corrupted", "The registered metadata is invalid or does not match the stored content.")
	case errors.Is(err, evidence.ErrArtifactTooLarge):
		utils.WriteProblem(c, http.StatusUnprocessableEntity, "ARTIFACT_TOO_LARGE",
			"Artifact is too large", "The artifact exceeds the configured download size limit.")
	case errors.Is(err, evidence.ErrArtifactBusy):
		utils.WriteProblem(c, http.StatusServiceUnavailable, "ARTIFACT_DOWNLOAD_BUSY",
			"Artifact download capacity exhausted", "All artifact download slots are in use. Try again later.")
	case errors.Is(err, evidence.ErrArtifactUnavailable):
		utils.WriteProblem(c, http.StatusBadGateway, "ARTIFACT_UNAVAILABLE",
			"Artifact unavailable", "The stored artifact could not be read.")
	default:
		utils.WriteProblem(c, http.StatusInternalServerError, "INTERNAL_ERROR",
			"Internal server error", "The artifact could not be loaded.")
	}
}

func (h *Handler) GetArtifactContent(
	c *gin.Context,
	artifactID generated.ArtifactID,
	_ generated.GetArtifactContentParams,
) {
	c.Header("Cache-Control", "no-store")
	if h.evidence == nil || h.artifacts == nil {
		h.notImplemented(c)
		return
	}
	artifact, content, err := h.prepareArtifactContent(c, uuid.UUID(artifactID))
	if err != nil {
		writeEvidenceArtifactError(c, err)
		return
	}
	defer content.Close()
	c.Header("ETag", `"`+artifact.SHA256+`"`)
	c.Header("Content-Disposition", "attachment")
	c.Header("X-Content-Type-Options", "nosniff")
	c.DataFromReader(http.StatusOK, artifact.ByteSize, artifact.MediaType, content, nil)
}

func (h *Handler) prepareArtifactContent(c *gin.Context, id uuid.UUID) (evidence.Artifact, io.ReadCloser, error) {
	ctx := c.Request.Context()
	if h.artifactReadTimeout > 0 && h.artifactWriteTimeout > 0 {
		deadline := time.Now().Add(h.artifactReadTimeout)
		controller := http.NewResponseController(c.Writer)
		// Leave a full write budget for either the verified file or a Problem response.
		_ = controller.SetWriteDeadline(deadline.Add(h.artifactWriteTimeout))
		defer func() {
			_ = controller.SetWriteDeadline(time.Now().Add(h.artifactWriteTimeout))
		}()
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}

	artifact, err := h.evidence.ReadArtifact(ctx, id)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = evidence.ErrArtifactUnavailable
		}
		return evidence.Artifact{}, nil, err
	}
	content, err := h.artifacts.Read(ctx, artifact.ObjectKey, artifact.ByteSize, artifact.SHA256)
	if err == nil && ctx.Err() != nil {
		_ = content.Close()
		return evidence.Artifact{}, nil, evidence.ErrArtifactUnavailable
	}
	return artifact, content, err
}

func (h *Handler) GetClaimEvidence(
	c *gin.Context,
	claimID generated.ClaimID,
	_ generated.GetClaimEvidenceParams,
) {
	if h.evidence == nil {
		h.notImplemented(c)
		return
	}
	snapshot, err := h.evidence.ReadClaimEvidence(c.Request.Context(), uuid.UUID(claimID))
	if err != nil {
		if errors.Is(err, evidence.ErrClaimNotFound) {
			utils.WriteProblem(c, http.StatusNotFound, "CLAIM_NOT_FOUND",
				"Claim not found", "The requested claim evidence could not be found.")
			return
		}
		utils.WriteProblem(c, http.StatusInternalServerError, "INTERNAL_ERROR",
			"Internal server error", "The claim evidence could not be loaded.")
		return
	}

	var validFrom, validTo *openapi_types.Date
	if snapshot.Claim.Temporal.ValidFrom != nil {
		validFrom = &openapi_types.Date{Time: *snapshot.Claim.Temporal.ValidFrom}
	}
	if snapshot.Claim.Temporal.ValidTo != nil {
		validTo = &openapi_types.Date{Time: *snapshot.Claim.Temporal.ValidTo}
	}

	response := generated.ClaimEvidence{
		Claim: generated.ClaimDetails{
			Id:                    openapi_types.UUID(snapshot.Claim.ID),
			Kind:                  generated.ClaimDetailsKind(snapshot.Claim.Kind),
			SubjectSourceRecordId: openapi_types.UUID(snapshot.Claim.SubjectSourceRecordID),
			ObjectSourceRecordId:  uuidPointer(snapshot.Claim.ObjectSourceRecordID),
			Predicate:             snapshot.Claim.Predicate,
			RawValue:              snapshot.Claim.RawValue,
			NormalizedValue:       snapshot.Claim.NormalizedValue,
			Qualifiers:            snapshot.Claim.Qualifiers,
			Temporal: generated.TemporalSpan{
				ValidFrom:          validFrom,
				ValidTo:            validTo,
				ValidFromPrecision: generated.DatePrecision(snapshot.Claim.Temporal.ValidFromPrecision),
				ValidToPrecision:   generated.DatePrecision(snapshot.Claim.Temporal.ValidToPrecision),
				TemporalBasis:      generated.TemporalBasis(snapshot.Claim.Temporal.TemporalBasis),
				SnapshotAt:         optionalEvidenceTimestamp(snapshot.Claim.Temporal.SnapshotAt),
			},
		},
		SourceRecord: generated.SourceRecordDetails{
			Id:         openapi_types.UUID(snapshot.SourceRecord.ID),
			SourceCode: snapshot.SourceRecord.SourceCode,
			RecordType: snapshot.SourceRecord.RecordType,
			ExternalId: snapshot.SourceRecord.ExternalID,
		},
		Processing: generated.ProcessingDetails{
			Id:                   openapi_types.UUID(snapshot.Processing.ID),
			SchemaVersion:        snapshot.Processing.SchemaVersion,
			AdapterVersion:       snapshot.Processing.AdapterVersion,
			ParserVersion:        snapshot.Processing.ParserVersion,
			MappingVersion:       snapshot.Processing.MappingVersion,
			NormalizationVersion: snapshot.Processing.NormalizationVersion,
		},
		Artifact: generated.ArtifactDetails{
			Id:          openapi_types.UUID(snapshot.Artifact.ID),
			Kind:        generated.ArtifactDetailsKind(snapshot.Artifact.Kind),
			MediaType:   snapshot.Artifact.MediaType,
			Sha256:      snapshot.Artifact.SHA256,
			ByteSize:    snapshot.Artifact.ByteSize,
			SourceUri:   snapshot.Artifact.SourceURI,
			PublishedAt: optionalEvidenceTimestamp(snapshot.Artifact.PublishedAt),
			RetrievedAt: evidenceTimestamp(snapshot.Artifact.RetrievedAt),
			ContentUrl:  "/api/v1/artifacts/" + snapshot.Artifact.ID.String() + "/content",
		},
		EvidenceLocator: snapshot.Locator,
		EvidenceExcerpt: snapshot.Excerpt,
	}
	payload, err := json.Marshal(response)
	if err != nil {
		utils.WriteProblem(c, http.StatusInternalServerError, "INTERNAL_ERROR",
			"Internal server error", "The claim evidence could not be serialized.")
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
}

func optionalEvidenceTimestamp(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	serialized := evidenceTimestamp(*value)
	return &serialized
}

func evidenceTimestamp(value time.Time) time.Time {
	utc := value.UTC()
	const maxOffsetSeconds = 23*60*60 + 59*60
	switch utc.Year() {
	case -1:
		return utc.In(time.FixedZone("", maxOffsetSeconds))
	case 10000:
		return utc.In(time.FixedZone("", -maxOffsetSeconds))
	default:
		return utc
	}
}

func (h *Handler) GetEntity(
	c *gin.Context,
	_ generated.EntityID,
	_ generated.GetEntityParams,
) {
	h.notImplemented(c)
}

func (h *Handler) ExpandEntity(
	c *gin.Context,
	_ generated.EntityID,
	_ generated.ExpandEntityParams,
) {
	h.notImplemented(c)
}

func (h *Handler) CreateInvestigation(
	c *gin.Context,
	params generated.CreateInvestigationParams,
) {
	input, err := h.bindCreateInvestigationRequest(c)
	if err != nil {
		status := http.StatusBadRequest
		code := "INVALID_REQUEST"
		title := "Invalid request"
		detail := "The request body does not match the HTTP API contract."
		var maxBytesError *http.MaxBytesError
		switch {
		case errors.Is(err, errUnsupportedMediaType):
			status = http.StatusUnsupportedMediaType
			code = "UNSUPPORTED_MEDIA_TYPE"
			title = "Unsupported media type"
			detail = "The request body must use application/json."
		case errors.As(err, &maxBytesError):
			status = http.StatusRequestEntityTooLarge
			code = "REQUEST_TOO_LARGE"
			title = "Request too large"
			detail = "The request body exceeds the allowed size."
		}
		utils.WriteProblem(
			c,
			status,
			code,
			title,
			detail,
		)
		return
	}
	if h.create == nil {
		h.notImplemented(c)
		return
	}

	subject, err := subjectFromGenerated(input.Subject)
	if err != nil {
		utils.WriteProblem(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid request", err.Error())
		return
	}
	command := investigations.CreateCommand{
		IdempotencyKey: params.IdempotencyKey.String(),
		RequestHash:    input.RequestHash,
		RawSubject:     input.RawSubject,
		Subject:        subject,
		Limits: investigations.Limits{
			Depth:       input.Limits.Depth,
			EntityLimit: input.Limits.EntityLimit,
			Sources:     append([]string(nil), input.Limits.Sources...),
		},
	}
	accepted, err := h.create.Create(c.Request.Context(), command)
	if err != nil {
		var conflict *investigations.IdempotencyConflictError
		var inProgress *investigations.IdempotencyInProgressError
		var sourceSelection *investigations.SourceSelectionError
		switch {
		case errors.As(err, &conflict):
			utils.WriteProblem(
				c,
				http.StatusConflict,
				"IDEMPOTENCY_CONFLICT",
				"Idempotency key conflict",
				"The same Idempotency-Key was used with a different request.",
			)
		case errors.As(err, &inProgress):
			utils.WriteProblem(
				c,
				http.StatusConflict,
				"IDEMPOTENCY_IN_PROGRESS",
				"Idempotency key in progress",
				"A request with this Idempotency-Key is already in progress.",
			)
		case errors.As(err, &sourceSelection):
			detail := "One or more selected sources are unknown or disabled."
			if len(sourceSelection.Unknown) > 0 {
				detail = "Unknown source codes: " + strings.Join(sourceSelection.Unknown, ", ") + "."
			} else if len(sourceSelection.Disabled) > 0 {
				detail = "Disabled source codes: " + strings.Join(sourceSelection.Disabled, ", ") + "."
			}
			utils.WriteProblem(
				c,
				http.StatusBadRequest,
				"SOURCE_NOT_AVAILABLE",
				"Source not available",
				detail,
			)
		default:
			utils.WriteProblem(
				c,
				http.StatusInternalServerError,
				"INTERNAL_ERROR",
				"Internal server error",
				"The investigation could not be created.",
			)
		}
		return
	}

	investigationID, err := uuid.Parse(accepted.ID)
	if err != nil {
		utils.WriteProblem(
			c,
			http.StatusInternalServerError,
			"INTERNAL_ERROR",
			"Internal server error",
			"The investigation could not be created.",
		)
		return
	}
	c.Header("Location", accepted.StatusURL)
	c.JSON(http.StatusAccepted, generated.InvestigationAccepted{
		Id:        investigationID,
		Status:    generated.InvestigationAcceptedStatusRunning,
		Stage:     generated.InvestigationAcceptedStageSubjectDiscovery,
		StatusUrl: accepted.StatusURL,
	})
}

func subjectFromGenerated(input generated.SubjectInput) (investigations.Subject, error) {
	if named, err := input.AsNamedSubjectInput(); err == nil && named.Name != "" {
		identifiers := copyIdentifierPointer(named.Identifiers)
		return investigations.Subject{
			Type:        string(named.Type),
			Name:        &named.Name,
			Identifiers: identifiers,
		}, nil
	}
	identified, err := input.AsIdentifiedSubjectInput()
	if err != nil {
		return investigations.Subject{}, err
	}
	identifiers := copyIdentifierMap(identified.Identifiers)
	return investigations.Subject{
		Type:        string(identified.Type),
		Identifiers: identifiers,
	}, nil
}

func copyIdentifierPointer(input *map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	result := make(map[string]string, len(*input))
	for key, value := range *input {
		result[key] = value
	}
	return result
}

func copyIdentifierMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	result := make(map[string]string, len(input))
	for key, value := range input {
		result[key] = value
	}
	return result
}

func (h *Handler) GetInvestigation(
	c *gin.Context,
	_ generated.InvestigationID,
	_ generated.GetInvestigationParams,
) {
	h.notImplemented(c)
}

func (h *Handler) CancelInvestigation(
	c *gin.Context,
	_ generated.InvestigationID,
	_ generated.CancelInvestigationParams,
) {
	h.notImplemented(c)
}

func (h *Handler) ListInvestigationEntities(
	c *gin.Context,
	_ generated.InvestigationID,
	_ generated.ListInvestigationEntitiesParams,
) {
	h.notImplemented(c)
}

func (h *Handler) GetInvestigationGraph(
	c *gin.Context,
	_ generated.InvestigationID,
	_ generated.GetInvestigationGraphParams,
) {
	h.notImplemented(c)
}

func (h *Handler) ListInvestigationReviews(
	c *gin.Context,
	_ generated.InvestigationID,
	_ generated.ListInvestigationReviewsParams,
) {
	h.notImplemented(c)
}

func (h *Handler) GetInvestigationTimeline(
	c *gin.Context,
	_ generated.InvestigationID,
	_ generated.GetInvestigationTimelineParams,
) {
	h.notImplemented(c)
}

func (h *Handler) GetRelationship(
	c *gin.Context,
	_ generated.RelationshipID,
	_ generated.GetRelationshipParams,
) {
	h.notImplemented(c)
}

func (h *Handler) GetReview(
	c *gin.Context,
	_ generated.ReviewID,
	_ generated.GetReviewParams,
) {
	h.notImplemented(c)
}

func (h *Handler) DecideReview(
	c *gin.Context,
	_ generated.ReviewID,
	_ generated.DecideReviewParams,
) {
	h.notImplemented(c)
}

func (h *Handler) RevertReviewDecision(
	c *gin.Context,
	_ generated.ReviewID,
	_ generated.RevertReviewDecisionParams,
) {
	h.notImplemented(c)
}
