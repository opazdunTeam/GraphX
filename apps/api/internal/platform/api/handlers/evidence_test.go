package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
)

type evidenceReaderStub struct {
	evidence evidence.ClaimEvidence
	artifact evidence.Artifact
	err      error
}

func (s *evidenceReaderStub) ReadClaimEvidence(context.Context, uuid.UUID) (evidence.ClaimEvidence, error) {
	return s.evidence, s.err
}

func (s *evidenceReaderStub) ReadArtifact(context.Context, uuid.UUID) (evidence.Artifact, error) {
	return s.artifact, s.err
}

type artifactReaderStub struct {
	content []byte
	err     error
}

func (s *artifactReaderStub) Read(context.Context, string, int64, string) ([]byte, error) {
	return s.content, s.err
}

func TestGetArtifactContentUsesRegisteredMediaTypeAndStrongETag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	artifactID := uuid.New()
	reader := &evidenceReaderStub{artifact: evidence.Artifact{
		ID: artifactID, Kind: "document", MediaType: "application/pdf",
		ObjectKey: "artifacts/v1/private", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ByteSize: 4, RetrievedAt: time.Now().UTC(),
	}}
	handler := &Handler{
		evidence:  reader,
		artifacts: &artifactReaderStub{content: []byte("PDF!")},
	}
	context, _ := gin.CreateTestContext(httptest.NewRecorder())
	context.Request = httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+artifactID.String()+"/content", nil)
	handler.GetArtifactContent(context, generated.ArtifactID(artifactID), generated.GetArtifactContentParams{})

	response := context.Writer
	if response.Status() != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Status())
	}
	if response.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("Content-Type = %q", response.Header().Get("Content-Type"))
	}
	if response.Header().Get("ETag") != `"`+reader.artifact.SHA256+`"` {
		t.Fatalf("ETag = %q", response.Header().Get("ETag"))
	}
}

func TestGetArtifactContentMapsMissingAndCorruptedObject(t *testing.T) {
	gin.SetMode(gin.TestMode)
	artifactID := uuid.New()
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{name: "missing", err: evidence.ErrArtifactNotFound, status: http.StatusNotFound, code: "ARTIFACT_NOT_FOUND"},
		{name: "corrupt", err: evidence.ErrArtifactCorrupt, status: http.StatusUnprocessableEntity, code: "ARTIFACT_CORRUPTED"},
		{name: "unavailable", err: evidence.ErrArtifactUnavailable, status: http.StatusBadGateway, code: "ARTIFACT_UNAVAILABLE"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reader := &evidenceReaderStub{artifact: evidence.Artifact{
				ID: artifactID, MediaType: "application/json",
				ObjectKey: "artifacts/v1/private", SHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				ByteSize: 2, RetrievedAt: time.Now().UTC(),
			}}
			handler := &Handler{evidence: reader, artifacts: &artifactReaderStub{err: test.err}}
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Request = httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+artifactID.String()+"/content", nil)
			handler.GetArtifactContent(context, generated.ArtifactID(artifactID), generated.GetArtifactContentParams{})
			if recorder.Code != test.status {
				t.Fatalf("status = %d, want %d", recorder.Code, test.status)
			}
			if recorder.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("Content-Type = %q", recorder.Header().Get("Content-Type"))
			}
			if !strings.Contains(recorder.Body.String(), test.code) {
				t.Fatalf("body = %s, want code %s", recorder.Body.String(), test.code)
			}
		})
	}
}
