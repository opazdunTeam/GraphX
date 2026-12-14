package router

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/handlers"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/config"
)

type reviewReaderStub struct {
	list              func(uuid.UUID, investigations.ReviewPageQuery) ([]byte, error)
	read              func(uuid.UUID) ([]byte, error)
	history, evidence func(uuid.UUID, *uuid.UUID) ([]byte, error)
}

func (s reviewReaderStub) ListReviews(_ context.Context, id uuid.UUID, query investigations.ReviewPageQuery) ([]byte, error) {
	return s.list(id, query)
}

func (s reviewReaderStub) ReadReview(_ context.Context, id uuid.UUID) ([]byte, error) {
	return s.read(id)
}

func (s reviewReaderStub) ReadReviewHistory(_ context.Context, id uuid.UUID, cursor *uuid.UUID) ([]byte, error) {
	return s.history(id, cursor)
}

func (s reviewReaderStub) ReadReviewRelatedEvidence(_ context.Context, id uuid.UUID, cursor *uuid.UUID) ([]byte, error) {
	return s.evidence(id, cursor)
}

func TestReviewRoutes(t *testing.T) {
	compiler, contracts := statusOpenAPICompiler(t)
	example, err := os.ReadFile(filepath.Join(contracts, "examples", "http", "match-review.json"))
	if err != nil {
		t.Fatal(err)
	}
	investigationID := uuid.MustParse("10000000-0000-4000-8000-000000000035")
	reviewID := uuid.MustParse("20000000-0000-4000-8000-000000000035")
	missingID := uuid.New()
	listPath := businessBaseURL + "/investigations/"
	readPath := businessBaseURL + "/reviews/"
	for _, tc := range []struct {
		name   string
		path   string
		status int
		schema string
	}{
		{"default list", listPath + investigationID.String() + "/reviews", 200, "ReviewPage"},
		{"page options", listPath + investigationID.String() + "/reviews?status=open&limit=1&cursor=" + reviewID.String(), 200, "ReviewPage"},
		{"detail", readPath + reviewID.String(), 200, "MatchReview"},
		{"bad limit", listPath + investigationID.String() + "/reviews?limit=101", 400, "Problem"},
		{"bad status", listPath + investigationID.String() + "/reviews?status=unknown", 400, "Problem"},
		{"bad cursor", listPath + investigationID.String() + "/reviews?cursor=unknown", 400, "Problem"},
		{"unknown investigation", listPath + missingID.String() + "/reviews", 404, "Problem"},
		{"unknown review", readPath + missingID.String(), 404, "Problem"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			reader := reviewReaderStub{
				list: func(id uuid.UUID, query investigations.ReviewPageQuery) ([]byte, error) {
					calls++
					if id == missingID {
						return nil, apperrors.ErrNotFound
					}
					if id != investigationID {
						t.Fatalf("investigation id = %s", id)
					}
					if tc.name == "page options" {
						if query.Limit != 1 || query.Status != "open" || query.After == nil || *query.After != reviewID {
							t.Fatalf("unexpected page options: %+v", query)
						}
					} else if query.Limit != 50 || query.Status != "" || query.After != nil {
						t.Fatalf("unexpected default page options: %+v", query)
					}
					return []byte(`{"items":[],"next_cursor":null}`), nil
				},
				read: func(id uuid.UUID) ([]byte, error) {
					calls++
					if id == missingID {
						return nil, investigations.ErrReviewNotFound
					}
					if id != reviewID {
						t.Fatalf("review id = %s", id)
					}
					return example, nil
				},
			}
			handler := handlers.New(&readinessStub{}, time.Second, config.Investigation{}, nil, nil, nil, nil).WithReviews(reader)
			router := NewRouter(slog.New(slog.NewTextHandler(io.Discard, nil)), handler)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body)
			}
			if response.Code == 400 && calls != 0 || response.Code != 400 && calls != 1 {
				t.Fatalf("read calls = %d", calls)
			}
			schema, err := compiler.Compile("https://example.test/openapi#/components/schemas/" + tc.schema)
			if err != nil {
				t.Fatal(err)
			}
			validateStatusJSON(t, schema, response.Body.Bytes())
		})
	}
}

func TestReviewContextRoutes(t *testing.T) {
	compiler, contracts := statusOpenAPICompiler(t)
	id, cursor := uuid.New(), uuid.New()
	for _, test := range []struct {
		path, schema, example string
	}{
		{"history", "ReviewHistoryPage", "review-history.json"},
		{"related-evidence", "ReviewRelatedEvidencePage", "review-related-evidence.json"},
	} {
		t.Run(test.path, func(t *testing.T) {
			example, err := os.ReadFile(filepath.Join(contracts, "examples", "http", test.example))
			if err != nil {
				t.Fatal(err)
			}
			read := func(got uuid.UUID, after *uuid.UUID) ([]byte, error) {
				if got != id {
					return nil, investigations.ErrReviewNotFound
				}
				if after == nil || *after != cursor {
					t.Fatalf("cursor = %v, want %s", after, cursor)
				}
				return example, nil
			}
			reader := reviewReaderStub{history: read, evidence: read}
			handler := handlers.New(&readinessStub{}, time.Second, config.Investigation{}, nil, nil, nil, nil).WithReviews(reader)
			router := NewRouter(slog.New(slog.NewTextHandler(io.Discard, nil)), handler)
			for _, request := range []struct {
				id     uuid.UUID
				cursor string
				status int
			}{
				{id, cursor.String(), http.StatusOK},
				{id, "invalid", http.StatusBadRequest},
				{uuid.New(), cursor.String(), http.StatusNotFound},
			} {
				path := businessBaseURL + "/reviews/" + request.id.String() + "/" + test.path + "?cursor=" + request.cursor
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
				if response.Code != request.status {
					t.Fatalf("status = %d, want %d: %s", response.Code, request.status, response.Body)
				}
				schema := "Problem"
				if request.status == http.StatusOK {
					schema = test.schema
				}
				compiled, err := compiler.Compile("https://example.test/openapi#/components/schemas/" + schema)
				if err != nil {
					t.Fatal(err)
				}
				validateStatusJSON(t, compiled, response.Body.Bytes())
			}
		})
	}
}
