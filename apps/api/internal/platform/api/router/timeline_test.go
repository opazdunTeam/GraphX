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

type timelineReaderStub struct {
	id       uuid.UUID
	timeline analysis.Timeline
	cursor   *analysis.TimelineCursor
	limit    int
	err      error
}

func (stub *timelineReaderStub) ReadTimeline(_ context.Context, id uuid.UUID, cursor *analysis.TimelineCursor, limit int) (analysis.Timeline, error) {
	if id != stub.id {
		return analysis.Timeline{}, apperrors.ErrNotFound
	}
	stub.cursor, stub.limit = cursor, limit
	return stub.timeline, stub.err
}

func TestTimelineRoute(t *testing.T) {
	compiler, contracts := statusOpenAPICompiler(t)
	const schemaBase = "https://example.test/openapi#/components/schemas/"
	timelineSchema, err := compiler.Compile(schemaBase + "InvestigationTimeline")
	if err != nil {
		t.Fatal(err)
	}
	problemSchema, err := compiler.Compile(schemaBase + "Problem")
	if err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile(filepath.Join(contracts, "examples", "http", "investigation-timeline.json"))
	if err != nil {
		t.Fatal(err)
	}
	validateStatusJSON(t, timelineSchema, example)

	reader := &timelineReaderStub{id: uuid.New(), timeline: analysis.Timeline{Version: 5}}
	handler := handlers.New(&readinessStub{}, time.Second, config.Investigation{}, nil, nil, nil, nil).WithTimeline(reader)
	router := NewRouter(slog.New(slog.NewTextHandler(io.Discard, nil)), handler)
	get := func(id, query string, status int) generated.InvestigationTimeline {
		t.Helper()
		response := httptest.NewRecorder()
		path := businessBaseURL + "/investigations/" + id + "/timeline" + query
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != status {
			t.Fatalf("GET %s = %d %s", path, response.Code, response.Body)
		}
		var dto generated.InvestigationTimeline
		if status == http.StatusOK {
			body := validateStatusJSON(t, timelineSchema, response.Body.Bytes())
			if err := json.Unmarshal(body, &dto); err != nil {
				t.Fatal(err)
			}
		} else {
			validateStatusJSON(t, problemSchema, response.Body.Bytes())
		}
		return dto
	}
	id := reader.id.String()
	get("invalid", "", http.StatusBadRequest)
	get(id, "?limit=101", http.StatusBadRequest)
	get(id, "?cursor=invalid", http.StatusBadRequest)
	get(uuid.NewString(), "", http.StatusNotFound)
	empty := get(id, "", http.StatusOK)
	if empty.Items == nil || len(empty.Items) != 0 || empty.StateVersion != 5 || empty.InvestigationId != reader.id ||
		empty.NextCursor != nil || reader.limit != 51 {
		t.Fatalf("empty timeline = %+v", empty)
	}

	claimID := uuid.New()
	eventDate := time.Date(2021, 5, 1, 0, 0, 0, 0, time.UTC)
	eventDay := int32((eventDate.Unix() - time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()) / 86400)
	event := analysis.TimelineItem{
		Kind: "event", Title: "Role appointment",
		EventDate: &eventDate, EventDatePrecision: "month", SortDay: &eventDay,
		Subject:  analysis.Entity{ID: uuid.New(), DisplayName: "Example", Type: "person", Status: "active"},
		Temporal: evidence.Temporal{ValidFromPrecision: "unknown", ValidToPrecision: "unknown", TemporalBasis: "explicit"},
		Evidence: analysis.Evidence{ClaimID: claimID, SourceCode: "kase"},
	}
	interval := event
	interval.Kind, interval.Title = "interval", "Organization role"
	interval.Evidence.ClaimID = uuid.New()
	interval.Temporal.ValidFrom, interval.Temporal.ValidFromPrecision = event.EventDate, "month"
	interval.RelatedEntity = &analysis.Entity{ID: uuid.New(), DisplayName: "Example organization", Type: "organization", Status: "active"}
	interval.EventDate, interval.EventDatePrecision = nil, "unknown"
	snapshot := interval
	snapshot.Kind = "snapshot"
	snapshot.Evidence.ClaimID = uuid.New()
	snapshot.Temporal = evidence.Temporal{
		ValidFromPrecision: "unknown", ValidToPrecision: "unknown", TemporalBasis: "snapshot",
		SnapshotAt: event.EventDate,
	}
	reader.timeline.Items = []analysis.TimelineItem{event, interval, snapshot}
	dto := get(id, "", http.StatusOK)
	if len(dto.Items) != 3 {
		t.Fatalf("timeline item count = %d", len(dto.Items))
	}
	first := dto.Items[0]
	if first.EventDate == nil || first.EventDate.Format(time.DateOnly) != "2021-05-01" ||
		first.EventDatePrecision != "month" || first.RelatedEntity != nil || first.Temporal.ValidFrom != nil ||
		first.Key != claimID.String() || first.Evidence[0].EvidenceUrl != businessBaseURL+"/claims/"+claimID.String()+"/evidence" {
		t.Fatalf("event DTO = %+v", first)
	}
	if second := dto.Items[1]; second.EventDate != nil || second.RelatedEntity == nil ||
		second.Temporal.ValidTo != nil || second.Temporal.ValidToPrecision != "unknown" {
		t.Fatalf("interval DTO = %+v", second)
	}
	if third := dto.Items[2]; third.EventDate != nil || third.Temporal.SnapshotAt == nil ||
		third.Temporal.ValidFrom != nil || third.Temporal.ValidTo != nil {
		t.Fatalf("snapshot DTO = %+v", third)
	}
	page := get(id, "?limit=1", http.StatusOK)
	if len(page.Items) != 1 || page.NextCursor == nil || reader.limit != 2 {
		t.Fatalf("first page = %+v", page)
	}
	reader.timeline.Items = reader.timeline.Items[1:]
	get(id, "?cursor="+*page.NextCursor, http.StatusOK)
	if reader.cursor == nil || reader.cursor.Day == nil || *reader.cursor.Day != eventDay ||
		reader.cursor.ClaimID != claimID {
		t.Fatalf("received cursor = %+v", reader.cursor)
	}
	edgeSnapshot := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	edgeDay := int32((edgeSnapshot.Unix() - time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()) / 86400)
	snapshot.Temporal.SnapshotAt, snapshot.SortDay = &edgeSnapshot, &edgeDay
	reader.timeline.Items = []analysis.TimelineItem{snapshot, event}
	page = get(id, "?limit=1", http.StatusOK)
	if page.NextCursor == nil || page.Items[0].Temporal.SnapshotAt == nil ||
		!page.Items[0].Temporal.SnapshotAt.Equal(edgeSnapshot) {
		t.Fatalf("snapshot with UTC year 10000: %+v", page)
	}
	get(id, "?cursor="+*page.NextCursor, http.StatusOK)
	if reader.cursor == nil || reader.cursor.Day == nil || *reader.cursor.Day != edgeDay ||
		reader.cursor.ClaimID != snapshot.Evidence.ClaimID {
		t.Fatalf("cursor for snapshot with UTC year 10000: %+v", reader.cursor)
	}
	reader.err = errors.New("database failure")
	get(id, "", http.StatusInternalServerError)
}
