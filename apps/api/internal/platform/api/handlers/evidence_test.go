package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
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

type artifactReadFunc func(context.Context, string, int64, string) (io.ReadCloser, error)

func (read artifactReadFunc) Read(ctx context.Context, key string, size int64, sha256 string) (io.ReadCloser, error) {
	return read(ctx, key, size, sha256)
}

func (s *artifactReaderStub) Read(context.Context, string, int64, string) (io.ReadCloser, error) {
	if s.err != nil {
		return nil, s.err
	}
	return io.NopCloser(strings.NewReader(string(s.content))), nil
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
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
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
	if recorder.Body.String() != "PDF!" || response.Header().Get("Content-Length") != "4" {
		t.Fatalf("artifact response body = %q, headers = %v", recorder.Body, response.Header())
	}
	if response.Header().Get("Content-Disposition") != "attachment" ||
		response.Header().Get("X-Content-Type-Options") != "nosniff" ||
		response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unsafe artifact response headers: %v", response.Header())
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
		{name: "too large", err: evidence.ErrArtifactTooLarge, status: http.StatusUnprocessableEntity, code: "ARTIFACT_TOO_LARGE"},
		{name: "busy", err: evidence.ErrArtifactBusy, status: http.StatusServiceUnavailable, code: "ARTIFACT_DOWNLOAD_BUSY"},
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
			if recorder.Header().Get("ETag") != "" || strings.Contains(recorder.Body.String(), reader.artifact.ObjectKey) {
				t.Fatalf("problem response discloses artifact details: %v %s", recorder.Header(), recorder.Body)
			}
		})
	}
}

func TestArtifactPreparationKeepsTimeToWriteProblem(t *testing.T) {
	gin.SetMode(gin.TestMode)
	artifactID := uuid.New()
	handler := (&Handler{
		evidence: &evidenceReaderStub{artifact: evidence.Artifact{ID: artifactID}},
		artifacts: artifactReadFunc(func(ctx context.Context, _ string, _ int64, _ string) (io.ReadCloser, error) {
			<-ctx.Done()
			return nil, evidence.ErrArtifactUnavailable
		}),
	}).WithArtifactTimeouts(200*time.Millisecond, time.Second)
	router := gin.New()
	router.GET("/content", func(ctx *gin.Context) {
		handler.GetArtifactContent(ctx, generated.ArtifactID(artifactID), generated.GetArtifactContentParams{})
	})
	server := httptest.NewUnstartedServer(router)
	server.Config.WriteTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second

	response, err := client.Get(server.URL + "/content")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusBadGateway || !strings.Contains(string(payload), "ARTIFACT_UNAVAILABLE") {
		t.Fatalf("response = %d %s, read error = %v", response.StatusCode, payload, err)
	}
}

func TestGetClaimEvidencePreservesDTOAndLocator(t *testing.T) {
	gin.SetMode(gin.TestMode)
	claimID, subjectID, objectID, runID, artifactID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	retrievedAt := time.Date(2026, 11, 20, 11, 30, 0, 0, time.UTC)
	sourceURI := "https://example.test/evidence"
	// A one-page PDF with the text "Table 1" on page 1 and a real xref table.
	const pdf = "%PDF-1.4\n" +
		"1 0 obj\n" +
		"<< /Type /Catalog /Pages 2 0 R >>\n" +
		"endobj\n" +
		"2 0 obj\n" +
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>\n" +
		"endobj\n" +
		"3 0 obj\n" +
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 144 144] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>\n" +
		"endobj\n" +
		"4 0 obj\n" +
		"<< /Length 39 >>\n" +
		"stream\n" +
		"BT /F1 12 Tf 12 120 Td (Table 1) Tj ET\n" +
		"endstream\n" +
		"endobj\n" +
		"5 0 obj\n" +
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\n" +
		"endobj\n" +
		"xref\n" +
		"0 6\n" +
		"0000000000 65535 f \n" +
		"0000000009 00000 n \n" +
		"0000000058 00000 n \n" +
		"0000000115 00000 n \n" +
		"0000000241 00000 n \n" +
		"0000000329 00000 n \n" +
		"trailer\n" +
		"<< /Size 6 /Root 1 0 R >>\n" +
		"startxref\n" +
		"399\n" +
		"%%EOF\n"
	for _, test := range []struct {
		mediaType string
		locator   map[string]any
		wire      string
		content   string
	}{
		{"application/json", map[string]any{"json_pointer": "/records/0/a~1b"}, `{"json_pointer":"/records/0/a~1b"}`, `{"records":[{"a/b":"Example"}]}`},
		{"text/csv", map[string]any{"csv_row": json.Number("2")}, `{"csv_row":2}`, "name\r\nExample\r\n"},
		{"application/pdf", map[string]any{"page_number": json.Number("1"), "fragment": "Table 1"}, `{"fragment":"Table 1","page_number":1}`, pdf},
	} {
		t.Run(test.mediaType, func(t *testing.T) {
			snapshot := evidence.ClaimEvidence{
				Claim: evidence.Claim{
					ID: claimID, Kind: "relationship", SubjectSourceRecordID: subjectID,
					ObjectSourceRecordID: &objectID, Predicate: "director_of",
					RawValue: json.Number("9007199254740993"), Qualifiers: map[string]any{},
					Temporal: evidence.Temporal{
						TemporalBasis: "snapshot", SnapshotAt: &retrievedAt,
						ValidFromPrecision: "unknown", ValidToPrecision: "unknown",
					},
				},
				Artifact: evidence.Artifact{
					ID: artifactID, Kind: "document", MediaType: test.mediaType,
					ObjectKey: "artifacts/v1/private", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(test.content))),
					ByteSize: int64(len(test.content)), SourceURI: &sourceURI, RetrievedAt: retrievedAt,
				},
				SourceRecord: evidence.SourceRecord{ID: subjectID, SourceCode: "fixture", RecordType: "person"},
				Processing: evidence.Processing{
					ID: runID, SchemaVersion: "person/1", AdapterVersion: "adapter/1",
					ParserVersion: "parser/1", MappingVersion: "mapping/1", NormalizationVersion: "normalizer/1",
				},
				Locator: test.locator,
			}
			if test.mediaType == "text/csv" {
				snapshot.Artifact.SourceURI = nil
			}
			handler := &Handler{
				evidence: &evidenceReaderStub{evidence: snapshot, artifact: snapshot.Artifact},
				artifacts: artifactReadFunc(func(_ context.Context, key string, size int64, hash string) (io.ReadCloser, error) {
					if key != snapshot.Artifact.ObjectKey || size != snapshot.Artifact.ByteSize || hash != snapshot.Artifact.SHA256 {
						t.Fatal("download used the wrong artifact metadata")
					}
					return io.NopCloser(strings.NewReader(test.content)), nil
				}),
			}
			router := gin.New()
			generated.RegisterHandlersWithOptions(router, handler, generated.GinServerOptions{BaseURL: "/api/v1"})
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/claims/"+claimID.String()+"/evidence", nil))

			var response generated.ClaimEvidence
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || recorder.Code != http.StatusOK {
				t.Fatalf("response = %d %s, decode error = %v", recorder.Code, recorder.Body, err)
			}
			if response.Claim.Id != claimID || response.Claim.SubjectSourceRecordId != subjectID ||
				response.Claim.ObjectSourceRecordId == nil || *response.Claim.ObjectSourceRecordId != objectID ||
				response.SourceRecord.Id != subjectID || response.Processing.Id != runID ||
				response.Claim.Temporal.SnapshotAt == nil || !response.Claim.Temporal.SnapshotAt.Equal(retrievedAt) ||
				response.Claim.Temporal.ValidFrom != nil || response.Claim.Temporal.ValidTo != nil ||
				response.Artifact.Id != artifactID || response.Artifact.MediaType != test.mediaType ||
				response.Artifact.ContentUrl != "/api/v1/artifacts/"+artifactID.String()+"/content" {
				t.Fatalf("unexpected evidence DTO: %s", recorder.Body)
			}
			body := recorder.Body.String()
			if snapshot.Artifact.SourceURI == nil && !strings.Contains(body, `"source_uri":null`) {
				t.Fatalf("artifact without public URI lost its explicit null: %s", body)
			}
			for _, field := range []string{`"evidence_locator":` + test.wire, `"raw_value":9007199254740993`, `"normalized_value":null`, `"evidence_excerpt":null`} {
				if !strings.Contains(body, field) {
					t.Errorf("missing %s in %s", field, body)
				}
			}
			if strings.Contains(body, snapshot.Artifact.ObjectKey) || strings.Contains(body, "object_key") {
				t.Fatalf("storage key in evidence DTO: %s", body)
			}
			content := httptest.NewRecorder()
			router.ServeHTTP(content, httptest.NewRequest(http.MethodGet, response.Artifact.ContentUrl, nil))
			if content.Code != http.StatusOK || content.Header().Get("Content-Type") != test.mediaType ||
				content.Header().Get("ETag") != `"`+response.Artifact.Sha256+`"` || content.Body.String() != test.content {
				t.Fatalf("locator's source artifact did not round-trip: %d %v %q", content.Code, content.Header(), content.Body)
			}
		})
	}
}

func TestGetClaimEvidenceSerializesTimestampAcrossYearBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	id := uuid.New()
	for _, test := range []struct {
		timestamp time.Time
		status    int
	}{
		{time.Date(10000, 1, 1, 0, 59, 59, 0, time.UTC), http.StatusOK},
		{time.Date(10001, 1, 1, 0, 0, 0, 0, time.UTC), http.StatusInternalServerError},
	} {
		handler := &Handler{evidence: &evidenceReaderStub{evidence: evidence.ClaimEvidence{
			Artifact: evidence.Artifact{RetrievedAt: test.timestamp},
		}}}
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/evidence", nil)
		handler.GetClaimEvidence(ctx, generated.ClaimID(id), generated.GetClaimEvidenceParams{})
		if recorder.Code != test.status {
			t.Fatalf("timestamp %v: got %d, want %d", test.timestamp, recorder.Code, test.status)
		}
		if test.status == http.StatusOK {
			var result generated.ClaimEvidence
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil || !result.Artifact.RetrievedAt.Equal(test.timestamp) {
				t.Fatalf("timestamp %v did not round-trip, response = %s, error = %v", test.timestamp, recorder.Body, err)
			}
		} else if recorder.Header().Get("Content-Type") != "application/problem+json" {
			t.Fatalf("unrepresentable timestamp produced %s", recorder.Header().Get("Content-Type"))
		}
	}
}
