package handlers

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/contractjson"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/utils"
)

const maxReviewDecisionRequestBytes = 1 << 20

type reviewDecisionRequest struct {
	ExpectedVersion int64
	Decision        string
	CandidateID     *string
	Reason          *string
	RequestHash     string
}

func (h *Handler) DecideReview(
	c *gin.Context,
	reviewID generated.ReviewID,
	params generated.DecideReviewParams,
) {
	h.writeReviewDecision(c, uuid.UUID(reviewID), uuid.UUID(params.IdempotencyKey), false)
}

func (h *Handler) RevertReviewDecision(
	c *gin.Context,
	reviewID generated.ReviewID,
	params generated.RevertReviewDecisionParams,
) {
	h.writeReviewDecision(c, uuid.UUID(reviewID), uuid.UUID(params.IdempotencyKey), true)
}

func (h *Handler) writeReviewDecision(c *gin.Context, reviewID, idempotencyKey uuid.UUID, revert bool) {
	if h.reviewDecisions == nil {
		h.notImplemented(c)
		return
	}
	input, err := bindReviewDecisionRequest(c, revert)
	if err != nil {
		status, code, title, detail := http.StatusBadRequest, "INVALID_REQUEST", "Invalid request",
			"The request body does not match the HTTP API contract."
		var maxBytesError *http.MaxBytesError
		switch {
		case errors.Is(err, errUnsupportedMediaType):
			status, code, title, detail = http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE",
				"Unsupported media type", "The request body must use application/json."
		case errors.As(err, &maxBytesError):
			status, code, title, detail = http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE",
				"Request too large", "The request body exceeds the allowed size."
		}
		utils.WriteProblem(c, status, code, title, detail)
		return
	}

	body, err := h.reviewDecisions.DecideReview(c.Request.Context(), investigations.ReviewDecisionCommand{
		ReviewID:        reviewID.String(),
		IdempotencyKey:  idempotencyKey.String(),
		RequestHash:     input.RequestHash,
		ExpectedVersion: input.ExpectedVersion,
		Decision:        input.Decision,
		CandidateID:     input.CandidateID,
		Reason:          input.Reason,
	})
	if err != nil {
		switch {
		case errors.Is(err, investigations.ErrReviewNotFound):
			utils.WriteProblem(c, http.StatusNotFound, "REVIEW_NOT_FOUND", "Review not found",
				"The requested review could not be found.")
		case errors.Is(err, investigations.ErrReviewVersionStale):
			utils.WriteProblem(c, http.StatusConflict, "STALE_REVIEW_VERSION", "Review has changed",
				"The review changed after it was loaded. Refresh it before deciding.")
		case errors.Is(err, investigations.ErrReviewAlreadyDecided):
			utils.WriteProblem(c, http.StatusConflict, "REVIEW_ALREADY_DECIDED", "Review is already decided",
				"The review is no longer open.")
		case errors.Is(err, investigations.ErrReviewNotDecided):
			utils.WriteProblem(c, http.StatusConflict, "REVIEW_NOT_DECIDED", "Review is open",
				"There is no current decision to revert.")
		case errors.Is(err, investigations.ErrReviewSourceInactive):
			utils.WriteProblem(c, http.StatusConflict, "REVIEW_SOURCE_INACTIVE", "Source run is inactive",
				"The source record is historical and cannot be linked again.")
		case errors.Is(err, investigations.ErrInvestigationClosed):
			utils.WriteProblem(c, http.StatusConflict, "INVESTIGATION_NOT_RUNNING", "Investigation is not running",
				"The review cannot be changed because its investigation is not running.")
		case errors.Is(err, investigations.ErrDecisionInvalid):
			utils.WriteProblem(c, http.StatusBadRequest, "INVALID_DECISION", "Invalid decision",
				"The selected candidate is not available for this review.")
		case errors.Is(err, investigations.ErrIdempotencyConflict):
			utils.WriteProblem(c, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency key conflict",
				"The same Idempotency-Key was used with a different request.")
		case errors.Is(err, investigations.ErrIdempotencyProgress):
			utils.WriteProblem(c, http.StatusConflict, "IDEMPOTENCY_IN_PROGRESS", "Idempotency key in progress",
				"A request with this Idempotency-Key is already in progress.")
		default:
			utils.WriteProblem(c, http.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error",
				"The review decision could not be saved.")
		}
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

func bindReviewDecisionRequest(c *gin.Context, revert bool) (reviewDecisionRequest, error) {
	if err := requireJSONContentType(c.GetHeader("Content-Type")); err != nil {
		return reviewDecisionRequest{}, err
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxReviewDecisionRequestBytes)
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return reviewDecisionRequest{}, err
	}
	canonicalBody, err := contractjson.Canonicalize(rawBody)
	if err != nil {
		return reviewDecisionRequest{}, fmt.Errorf("decode request body: %w", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &fields); err != nil || fields == nil {
		return reviewDecisionRequest{}, errors.New("request body must be an object")
	}
	required := []string{"expected_version", "reason"}
	if !revert {
		required = append(required, "decision", "candidate_id")
	}
	for _, key := range required {
		if _, ok := fields[key]; !ok {
			return reviewDecisionRequest{}, fmt.Errorf("required request field %q is missing", key)
		}
	}
	if len(fields) != len(required) {
		return reviewDecisionRequest{}, errors.New("request includes unknown fields")
	}

	var decoded struct {
		ExpectedVersion int64           `json:"expected_version"`
		Decision        string          `json:"decision"`
		CandidateID     json.RawMessage `json:"candidate_id"`
		Reason          json.RawMessage `json:"reason"`
	}
	decoder := json.NewDecoder(bytes.NewReader(canonicalBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return reviewDecisionRequest{}, fmt.Errorf("decode request body: %w", err)
	}
	if err := ensureJSONDocumentEnded(decoder); err != nil {
		return reviewDecisionRequest{}, err
	}
	if decoded.ExpectedVersion < 1 || decoded.ExpectedVersion > 1<<53-1 ||
		!isExactReviewVersion(string(fields["expected_version"]), decoded.ExpectedVersion) {
		return reviewDecisionRequest{}, errors.New("expected_version must be a positive safe integer")
	}
	if revert {
		decoded.Decision = "revert"
	} else if decoded.Decision != "select_candidate" && decoded.Decision != "none_of_above" {
		return reviewDecisionRequest{}, errors.New("decision is not supported")
	}

	var candidateID *string
	if revert || bytes.Equal(bytes.TrimSpace(decoded.CandidateID), []byte("null")) {
		if decoded.Decision == "select_candidate" {
			return reviewDecisionRequest{}, errors.New("select_candidate requires candidate_id")
		}
	} else {
		var id string
		if err := json.Unmarshal(decoded.CandidateID, &id); err != nil {
			return reviewDecisionRequest{}, errors.New("candidate_id must be a UUID or null")
		}
		parsed, err := uuid.Parse(id)
		if err != nil || !strings.EqualFold(id, parsed.String()) {
			return reviewDecisionRequest{}, errors.New("candidate_id must be a UUID")
		}
		if decoded.Decision == "none_of_above" {
			return reviewDecisionRequest{}, errors.New("none_of_above requires a null candidate_id")
		}
		canonicalID := parsed.String()
		candidateID = &canonicalID
	}

	var reason *string
	if !bytes.Equal(bytes.TrimSpace(decoded.Reason), []byte("null")) {
		var value string
		if err := json.Unmarshal(decoded.Reason, &value); err != nil {
			return reviewDecisionRequest{}, errors.New("reason must be a string or null")
		}
		if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 2000 || strings.ContainsRune(value, 0) {
			return reviewDecisionRequest{}, errors.New("reason must contain between 1 and 2000 characters and no NUL")
		}
		reason = &value
	}
	if revert && reason == nil {
		return reviewDecisionRequest{}, errors.New("reason is required for revert")
	}

	hash := sha256.Sum256(canonicalBody)
	return reviewDecisionRequest{
		ExpectedVersion: decoded.ExpectedVersion,
		Decision:        decoded.Decision,
		CandidateID:     candidateID,
		Reason:          reason,
		RequestHash:     fmt.Sprintf("%x", hash),
	}, nil
}

func isExactReviewVersion(raw string, version int64) bool {
	mantissa := raw
	var exponent int
	if split := strings.IndexAny(raw, "eE"); split >= 0 {
		mantissa = raw[:split]
		var err error
		exponent, err = strconv.Atoi(raw[split+1:])
		if err != nil {
			return false
		}
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	significant := strings.TrimRight(digits, "0")
	want := strconv.FormatInt(version, 10)
	wantSignificant := strings.TrimRight(want, "0")
	return significant == wantSignificant && exponent == len(fraction)-len(digits)+len(want)
}
