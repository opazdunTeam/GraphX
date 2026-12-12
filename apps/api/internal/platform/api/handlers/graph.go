package handlers

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/analysis"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/maperrors"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func (h *Handler) WithGraph(reader analysis.Reader) *Handler {
	h.graph = reader
	return h
}

func (h *Handler) GetInvestigationGraph(c *gin.Context, id generated.InvestigationID, params generated.GetInvestigationGraphParams) {
	if h.graph == nil {
		h.notImplemented(c)
		return
	}
	limit, depth := analysis.DefaultLimit, analysis.DefaultDepth
	if params.Limit != nil {
		limit = *params.Limit
	}
	if params.Depth != nil {
		depth = *params.Depth
	}
	if !validGraphRequest(c, "investigation_id", id) ||
		limit < 1 || limit > analysis.MaxLimit || depth < 0 || depth > analysis.MaxDepth {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}

	snapshot, err := h.graph.ReadGraph(c.Request.Context(), id, limit, depth)
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	derived, hypotheses, truncated := analysis.Links(snapshot.Relationships, limit,
		params.IncludeDerived != nil && *params.IncludeDerived,
		params.IncludeHypotheses != nil && *params.IncludeHypotheses)
	dto := generated.InvestigationGraph{
		InvestigationId:    id,
		StateVersion:       snapshot.Version,
		GeneratedAt:        snapshot.GeneratedAt.UTC(),
		Incomplete:         snapshot.Incomplete || truncated,
		UnavailableSources: append([]string{}, snapshot.UnavailableSources...),
		Nodes:              make([]generated.GraphNode, 0, len(snapshot.Nodes)),
		FactualEdges:       make([]generated.FactualGraphEdge, 0, len(snapshot.Relationships)),
		DerivedEdges:       make([]generated.DerivedGraphEdge, 0, len(derived)),
		Hypotheses:         make([]generated.HypothesisGraphEdge, 0, len(hypotheses)),
	}
	for _, node := range snapshot.Nodes {
		dto.Nodes = append(dto.Nodes, generated.GraphNode{
			Entity: graphEntity(node.Entity), Root: node.Root, Depth: node.Depth,
			Evidence: evidenceSummaries(node.Evidence),
		})
	}
	for _, relationship := range snapshot.Relationships {
		dto.FactualEdges = append(dto.FactualEdges, generated.FactualGraphEdge{
			RelationshipId: relationship.ID, SourceEntityId: relationship.Source.ID,
			TargetEntityId: relationship.Target.ID, Type: relationship.Type,
			SourceRole: relationship.SourceRole, TargetRole: relationship.TargetRole, Share: relationship.Share,
			ShareExact: relationship.ShareExact, Temporal: temporalSpan(relationship.Temporal),
			Evidence: evidenceSummaries(relationship.Evidence),
		})
	}
	for _, link := range derived {
		dto.DerivedEdges = append(dto.DerivedEdges, generated.DerivedGraphEdge{
			Key: link.Key, Type: link.Type, SourceEntityId: link.Source, TargetEntityId: link.Target,
			RuleCode: link.Rule, RuleVersion: link.Version, Explanation: link.Explanation,
			SupportingRelationshipIds: link.RelationshipIDs, SupportingClaimIds: evidenceClaimIDs(link.Evidence),
			Evidence: evidenceSummaries(link.Evidence),
		})
	}
	for _, link := range hypotheses {
		dto.Hypotheses = append(dto.Hypotheses, generated.HypothesisGraphEdge{
			Key: link.Key, Type: link.Type, SourceEntityId: link.Source, TargetEntityId: link.Target,
			RuleCode: link.Rule, RuleVersion: link.Version, Explanation: link.Explanation,
			Limitations: link.Limitations, SupportingClaimIds: evidenceClaimIDs(link.Evidence),
			Evidence: evidenceSummaries(link.Evidence),
		})
	}
	c.JSON(http.StatusOK, dto)
}

func (h *Handler) GetRelationship(c *gin.Context, id generated.RelationshipID, params generated.GetRelationshipParams) {
	if h.graph == nil {
		h.notImplemented(c)
		return
	}
	limit := analysis.DefaultLimit
	if params.Limit != nil {
		limit = *params.Limit
	}
	if !validGraphRequest(c, "relationship_id", id) || limit < 1 || limit > analysis.MaxLimit ||
		(params.Cursor != nil && !strings.EqualFold(c.Query("cursor"), params.Cursor.String())) {
		maperrors.HandleError(c, apperrors.ErrInvalidInput)
		return
	}
	relationship, err := h.graph.ReadRelationship(c.Request.Context(), id, params.Cursor, limit+1)
	if err != nil {
		maperrors.HandleError(c, err)
		return
	}
	dto := generated.RelationshipDetails{
		Id: relationship.ID, Type: relationship.Type,
		ProjectionClaimId: relationship.ProjectionClaimID,
		Source:            graphEntity(relationship.Source), Target: graphEntity(relationship.Target),
		SourceRole: relationship.SourceRole, TargetRole: relationship.TargetRole, Share: relationship.Share,
		ShareExact: relationship.ShareExact,
		Attributes: map[string]any{}, Temporal: temporalSpan(relationship.Temporal),
		Evidence: evidenceSummaries(relationship.Evidence),
	}
	if len(dto.Evidence) > limit {
		dto.Evidence = dto.Evidence[:limit]
		dto.NextCursor = &dto.Evidence[limit-1].ClaimId
	}
	c.JSON(http.StatusOK, dto)
}

func validGraphRequest(c *gin.Context, pathParam string, id uuid.UUID) bool {
	_, err := url.ParseQuery(c.Request.URL.RawQuery)
	return err == nil && strings.EqualFold(c.Param(pathParam), id.String())
}

func graphEntity(entity analysis.Entity) generated.EntitySummary {
	return generated.EntitySummary{
		Id: entity.ID, DisplayName: entity.DisplayName,
		Type: generated.EntityType(entity.Type), Status: generated.EntityState(entity.Status),
	}
}

func evidenceSummaries(items []analysis.Evidence) []generated.EvidenceSummary {
	result := make([]generated.EvidenceSummary, 0, len(items))
	for _, item := range items {
		result = append(result, generated.EvidenceSummary{
			ClaimId: item.ClaimID, SourceCode: item.SourceCode, Excerpt: item.Excerpt,
			EvidenceUrl: "/api/v1/claims/" + item.ClaimID.String() + "/evidence",
		})
	}
	return result
}

func evidenceClaimIDs(items []analysis.Evidence) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ClaimID)
	}
	return ids
}
