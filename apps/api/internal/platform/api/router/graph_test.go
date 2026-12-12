package router

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/analysis"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/handlers"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/config"
)

type graphReaderStub struct {
	graph        analysis.Graph
	relationship analysis.Relationship
	limit, depth int
	err          error
}

func (stub *graphReaderStub) ReadGraph(_ context.Context, id uuid.UUID, limit, depth int) (analysis.Graph, error) {
	if id == uuid.Nil {
		return analysis.Graph{}, apperrors.ErrNotFound
	}
	stub.limit, stub.depth = limit, depth
	return stub.graph, stub.err
}

func (stub *graphReaderStub) ReadRelationship(_ context.Context, id uuid.UUID, cursor *uuid.UUID, limit int) (analysis.Relationship, error) {
	if stub.relationship.ID != id {
		return analysis.Relationship{}, apperrors.ErrNotFound
	}
	result := stub.relationship
	if cursor != nil {
		index := slices.IndexFunc(result.Evidence, func(item analysis.Evidence) bool {
			return item.ClaimID == *cursor
		})
		result.Evidence = result.Evidence[index+1:]
	}
	result.Evidence = result.Evidence[:min(limit, len(result.Evidence))]
	return result, stub.err
}

func TestGraphRoutes(t *testing.T) {
	compiler, contracts := statusOpenAPICompiler(t)
	const schemaBase = "https://example.test/openapi#/components/schemas/"
	graphSchema, err := compiler.Compile(schemaBase + "InvestigationGraph")
	if err != nil {
		t.Fatal(err)
	}
	detailsSchema, err := compiler.Compile(schemaBase + "RelationshipDetails")
	if err != nil {
		t.Fatal(err)
	}
	problemSchema, err := compiler.Compile(schemaBase + "Problem")
	if err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile(filepath.Join(contracts, "examples", "http", "investigation-graph.json"))
	if err != nil {
		t.Fatal(err)
	}
	validateStatusJSON(t, graphSchema, example)

	entity := func(kind string) analysis.Entity {
		return analysis.Entity{ID: uuid.New(), Type: kind, DisplayName: "Example " + kind, Status: "active"}
	}
	left, right, organization := entity("person"), entity("person"), entity("organization")
	relationship := func(source analysis.Entity) analysis.Relationship {
		claimID := uuid.New()
		return analysis.Relationship{
			ID: uuid.New(), ProjectionClaimID: claimID, Source: source, Target: organization, Type: "organization_role",
			Temporal: evidence.Temporal{ValidFromPrecision: "unknown", ValidToPrecision: "unknown", TemporalBasis: "unknown"},
			Evidence: []analysis.Evidence{{ClaimID: claimID, SourceCode: "fixture"}},
		}
	}
	first, second := relationship(left), relationship(right)
	share, shareExact := 100.0, "99.999999999999999"
	first.Share, first.ShareExact = &share, &shareExact
	reader := &graphReaderStub{
		graph: analysis.Graph{
			Version: 3, GeneratedAt: time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC), Incomplete: true,
			UnavailableSources: []string{"kase"},
		},
		relationship: first,
	}
	handler := handlers.New(&readinessStub{}, time.Second, config.Investigation{}, nil, nil, nil, nil).WithGraph(reader)
	router := NewRouter(slog.New(slog.NewTextHandler(io.Discard, nil)), handler)
	get := func(path string, status int) []byte {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, businessBaseURL+path, nil))
		if response.Code != status {
			t.Fatalf("GET %s = %d %s", path, response.Code, response.Body)
		}
		if status >= 400 {
			validateStatusJSON(t, problemSchema, response.Body.Bytes())
		}
		return response.Body.Bytes()
	}

	path := "/investigations/" + uuid.NewString() + "/graph"
	checkGraph := func(query string) generated.InvestigationGraph {
		t.Helper()
		body := validateStatusJSON(t, graphSchema, get(path+query, http.StatusOK))
		var dto generated.InvestigationGraph
		if err := json.Unmarshal(body, &dto); err != nil {
			t.Fatal(err)
		}
		return dto
	}
	empty := checkGraph("")
	if len(empty.Nodes) != 0 || !empty.Incomplete || reader.limit != 50 || reader.depth != 2 {
		t.Fatalf("empty graph or its effective bounds = %+v, %d/%d", empty, reader.limit, reader.depth)
	}
	reader.graph.Nodes = []analysis.Node{
		{Entity: left, Root: true, Evidence: first.Evidence},
		{Entity: right, Evidence: second.Evidence},
		{Entity: organization, Depth: 1},
	}
	reader.graph.Relationships = []analysis.Relationship{first, second}
	factual := checkGraph("?depth=1&limit=3")
	if len(factual.Nodes) != 3 || len(factual.FactualEdges) != 2 ||
		len(factual.DerivedEdges) != 0 || len(factual.Hypotheses) != 0 ||
		reader.limit != 3 || reader.depth != 1 || factual.StateVersion != 3 ||
		!factual.Incomplete || len(factual.UnavailableSources) != 1 || factual.UnavailableSources[0] != "kase" ||
		len(factual.Nodes[0].Evidence) != 1 || factual.Nodes[0].Evidence[0].ClaimId != first.Evidence[0].ClaimID {
		t.Fatalf("factual graph = %+v", factual)
	}

	derived := checkGraph("?include_derived=true")
	onlyHypotheses := checkGraph("?include_hypotheses=true")
	both := checkGraph("?include_derived=true&include_hypotheses=true")
	if len(derived.DerivedEdges) != 1 || len(derived.Hypotheses) != 0 ||
		len(onlyHypotheses.DerivedEdges) != 0 || len(onlyHypotheses.Hypotheses) != 1 ||
		len(both.DerivedEdges) != 1 || len(both.Hypotheses) != 1 {
		t.Fatalf("analytics arrays = %+v / %+v / %+v", derived, onlyHypotheses, both)
	}
	d, h := both.DerivedEdges[0], both.Hypotheses[0]
	if d.Key != derived.DerivedEdges[0].Key || h.Key != onlyHypotheses.Hypotheses[0].Key ||
		d.RuleCode != "shared_organization" || d.RuleVersion != "1" || len(d.SupportingRelationshipIds) != 2 ||
		d.SupportingRelationshipIds[0] != first.ID || d.SupportingRelationshipIds[1] != second.ID ||
		len(d.SupportingClaimIds) != 2 || d.SupportingClaimIds[0] != first.Evidence[0].ClaimID ||
		d.SupportingClaimIds[1] != second.Evidence[0].ClaimID || len(h.Limitations) == 0 ||
		h.Key == d.Key || h.RuleCode != "undated_roles" {
		t.Fatalf("analytical edges = %+v and %+v", d, h)
	}

	relationshipPath := "/relationships/" + factual.FactualEdges[0].RelationshipId.String()
	checkDetails := func(query string) generated.RelationshipDetails {
		t.Helper()
		body := validateStatusJSON(t, detailsSchema, get(relationshipPath+query, http.StatusOK))
		var details generated.RelationshipDetails
		if err := json.Unmarshal(body, &details); err != nil {
			t.Fatal(err)
		}
		return details
	}
	details := checkDetails("")
	wantURL := businessBaseURL + "/claims/" + first.Evidence[0].ClaimID.String() + "/evidence"
	if details.Id != first.ID || details.Source.Id != left.ID || details.Target.Id != organization.ID ||
		len(details.Evidence) != 1 || details.Evidence[0].EvidenceUrl != wantURL ||
		details.Share == nil || *details.Share != share ||
		details.ShareExact == nil || *details.ShareExact != shareExact ||
		factual.FactualEdges[0].Share == nil || *factual.FactualEdges[0].Share != share ||
		factual.FactualEdges[0].ShareExact == nil || *factual.FactualEdges[0].ShareExact != shareExact ||
		details.Evidence[0] != factual.FactualEdges[0].Evidence[0] {
		t.Fatalf("details = %+v", details)
	}
	reader.relationship.Evidence = append(reader.relationship.Evidence, second.Evidence[0])
	page := checkDetails("?limit=1")
	if len(page.Evidence) != 1 || page.NextCursor == nil || *page.NextCursor != page.Evidence[0].ClaimId {
		t.Fatalf("first evidence page = %+v", page)
	}
	next := checkDetails("?limit=1&cursor=" + page.NextCursor.String())
	if len(next.Evidence) != 1 || next.Evidence[0].ClaimId != second.Evidence[0].ClaimID || next.NextCursor != nil ||
		next.ProjectionClaimId != first.ProjectionClaimID {
		t.Fatalf("next evidence page = %+v", next)
	}
	last := checkDetails("?cursor=" + next.Evidence[0].ClaimId.String())
	if len(last.Evidence) != 0 || last.NextCursor != nil || last.Id != first.ID {
		t.Fatalf("empty evidence page = %+v", last)
	}
	for _, query := range []string{
		"?limit=0", "?limit=101", "?depth=-1", "?depth=6", "?limit=abc", "?include_derived=abc",
		"?limit=%zz", "?limit=1;depth=0",
	} {
		get(path+query, http.StatusBadRequest)
	}
	for _, query := range []string{"?limit=0", "?cursor=invalid", "?limit=%zz",
		"?cursor=" + strings.ReplaceAll(page.NextCursor.String(), "-", "")} {
		get(relationshipPath+query, http.StatusBadRequest)
	}
	get("/investigations/"+uuid.Nil.String()+"/graph", http.StatusNotFound)
	get("/relationships/"+uuid.NewString(), http.StatusNotFound)
	get("/relationships/invalid", http.StatusBadRequest)
	const privateError = "private database diagnostics"
	reader.err = errors.New(privateError)
	for _, endpoint := range []string{path, relationshipPath} {
		if body := get(endpoint, http.StatusInternalServerError); strings.Contains(string(body), privateError) {
			t.Fatalf("private diagnostics in problem response: %s", body)
		}
	}
}
