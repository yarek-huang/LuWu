package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Error codes for the `error.code` field of the API contract (§4.1).
const (
	CodeUnauthenticated         = "UNAUTHENTICATED"
	CodeSessionInvalid          = "SESSION_INVALID"
	CodeSessionExpired          = "SESSION_EXPIRED"
	CodeBootstrapTokenRejected  = "BOOTSTRAP_TOKEN_REJECTED"
	CodeTicketRejected          = "TICKET_REJECTED"
	CodePasswordRejected        = "PASSWORD_REJECTED"
	CodeRateLimited             = "RATE_LIMITED"
	CodeLocalAdminRejected      = "LOCAL_ADMIN_REJECTED"
	CodeHostNotAllowed          = "HOST_NOT_ALLOWED"
	CodeOriginRequired          = "ORIGIN_REQUIRED"
	CodeOriginNotAllowed        = "ORIGIN_NOT_ALLOWED"
	CodeCSRFRequired            = "CSRF_REQUIRED"
	CodeCSRFInvalid             = "CSRF_INVALID"
	CodeIdempotencyKeyRequired  = "IDEMPOTENCY_KEY_REQUIRED"
	CodeIdempotencyConflict     = "IDEMPOTENCY_CONFLICT"
	CodePreconditionRequired    = "PRECONDITION_REQUIRED"
	CodePreconditionInvalid     = "PRECONDITION_INVALID"
	CodeRevisionMismatch        = "REVISION_MISMATCH"
	CodeRecoveryReadOnly        = "RECOVERY_READ_ONLY"
	CodeNotInRecovery           = "NOT_IN_RECOVERY"
	CodeConfirmationRequired    = "CONFIRMATION_REQUIRED"
	CodeNotFound                = "NOT_FOUND"
	CodeMethodNotAllowed        = "METHOD_NOT_ALLOWED"
	CodeRepositoryExists        = "REPOSITORY_EXISTS"
	CodeInvalidRequest          = "INVALID_REQUEST"
	CodeInvalidBody             = "INVALID_BODY"
	CodeInvalidPath             = "INVALID_PATH"
	CodeAliasConflict           = "REPOSITORY_ALIAS_CONFLICT"
	CodeEndpointAliasConflict   = "ENDPOINT_ALIAS_CONFLICT"
	CodeCapabilityUnavailable   = "CAPABILITY_UNAVAILABLE"
	CodeDependencyCycle         = "DEPENDENCY_CYCLE"
	CodeMaterialUnavailable     = "MATERIAL_CONTENT_UNAVAILABLE"
	CodePlanChanged             = "PLAN_CHANGED"
	CodePreflightUnusable       = "PREFLIGHT_UNUSABLE"
	CodeRequireReopen           = "REQUIRE_REOPEN"
	CodeReviewStale             = "REVIEW_STALE"
	CodeEvidenceStale           = "EVIDENCE_STALE"
	CodeEvidenceConflict        = "EVIDENCE_CONFLICT"
	CodeMissingEvidence         = "MISSING_EVIDENCE"
	CodeMissingCandidate        = "MISSING_REPO_CANDIDATE"
	CodeNotAcceptable           = "NOT_ACCEPTABLE"
	CodeConflict                = "CONFLICT"
	CodeStoreBusy               = "STORE_BUSY"
	CodeStoreFault              = "STORE_FAULT"
	CodeCommitOutcomeUnknown    = "COMMIT_OUTCOME_UNKNOWN"
	CodeInternal                = "INTERNAL"
	CodeStreamUnavailable       = "STREAM_UNAVAILABLE"
	CodeUnsupportedStreamTarget = "UNSUPPORTED_STREAM_TARGET"
)

// apiError is the `error` object of an API response.
type apiError struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	Retryable bool           `json:"retryable"`
	status    int
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func newError(status int, code, message string) *apiError {
	return &apiError{Code: code, Message: message, status: status}
}

func (e *apiError) with(key string, value any) *apiError {
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	e.Details[key] = value
	return e
}

func (e *apiError) retryable(v bool) *apiError {
	e.Retryable = v
	return e
}

// errorEnvelope is the whole body of a failed response.
type errorEnvelope struct {
	Error     *apiError `json:"error"`
	RequestID string    `json:"request_id"`
}

// storeError maps a persistence error onto the API contract. Nothing about
// SQL text or file paths reaches the client.
func storeError(err error) *apiError {
	switch {
	case errors.Is(err, sqlite.ErrStoreBusy):
		return newError(http.StatusServiceUnavailable, CodeStoreBusy,
			"存储繁忙，请用同一 Idempotency-Key 重试").retryable(true)
	case errors.Is(err, sqlite.ErrStorageFault):
		return newError(http.StatusServiceUnavailable, CodeStoreFault,
			"存储故障，写入已暂停，需要先修复存储并探测").retryable(false)
	case errors.Is(err, sqlite.ErrCommitOutcomeUnknown):
		return newError(http.StatusServiceUnavailable, CodeCommitOutcomeUnknown,
			"提交结果不明，请用同一 Idempotency-Key 重试以读取原结果").retryable(true)
	case errors.Is(err, sqlite.ErrStaleRevision):
		return newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
			"修订已变化，请重新读取后重试")
	case errors.Is(err, sqlite.ErrNotFound):
		return newError(http.StatusNotFound, CodeNotFound, "对象不存在")
	case errors.Is(err, sqlite.ErrConflict):
		return newError(http.StatusConflict, CodeInvalidRequest, "写入被唯一性或外键约束拒绝")
	default:
		return newError(http.StatusInternalServerError, CodeInternal, "内部错误").retryable(true)
	}
}

// writeError renders a failed response in the unified envelope.
func writeError(w http.ResponseWriter, r *http.Request, err *apiError) {
	if err.status == 0 {
		err.status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(err.status)
	body, mErr := json.Marshal(errorEnvelope{Error: err, RequestID: requestID(r)})
	if mErr != nil {
		return
	}
	_, _ = w.Write(append(body, '\n'))
}

// storedResult is the part of a response an idempotency record keeps. It
// carries the original request_id so a replay really returns the first result.
type storedResult struct {
	Data      json.RawMessage `json:"data,omitempty"`
	Revision  *int64          `json:"revision,omitempty"`
	RequestID string          `json:"request_id"`
}

// envelope is the success body: data, revision and request_id.
type envelope struct {
	Data      json.RawMessage `json:"data,omitempty"`
	Revision  *int64          `json:"revision,omitempty"`
	RequestID string          `json:"request_id"`
	Replayed  bool            `json:"replayed,omitempty"`
}

// result is what an operation produced before it is written to the client.
type result struct {
	status   int
	data     any
	revision *int64
	location string
	headers  map[string]string
	// storedData, when set, is what the idempotency record keeps instead of
	// data. It exists for results that carry a one time credential: the plain
	// value goes to the caller once and never into the generic result store,
	// so a replay can report the object without handing the credential out
	// again.
	storedData any
}

// writeResult renders a success response.
func (s *Server) writeResult(w http.ResponseWriter, r *http.Request, res result, replayed bool) {
	var raw json.RawMessage
	if res.data != nil {
		body, err := json.Marshal(res.data)
		if err != nil {
			writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "响应编码失败"))
			return
		}
		raw = body
	}
	env := envelope{
		Data:      raw,
		Revision:  res.revision,
		RequestID: requestID(r),
		Replayed:  replayed,
	}
	body, err := json.Marshal(env)
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "响应编码失败"))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if res.revision != nil {
		w.Header().Set("ETag", etag(*res.revision))
	}
	for k, v := range res.headers {
		w.Header().Set(k, v)
	}
	if res.location != "" {
		w.Header().Set("Location", res.location)
	}
	status := res.status
	if replayed {
		// A replay is a completed read of a stored result, not a new creation.
		status = http.StatusOK
		w.Header().Set("Idempotent-Replay", "true")
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

func etag(revision int64) string { return `"` + strconv.FormatInt(revision, 10) + `"` }
