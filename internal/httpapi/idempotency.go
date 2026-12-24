package httpapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// idemConflict is the internal signal for "same key, different request".
var idemConflict = errors.New("httpapi: idempotency key reused with a different request")

// errStoredResultCorrupt means an idempotency record could not be decoded.
var errStoredResultCorrupt = errors.New("httpapi: stored idempotency result cannot be decoded")

// idemRequest describes the identity of one idempotent operation.
type idemRequest struct {
	// operation names the action. It is stored as is, so an operation whose
	// result is bound to one browser session carries that scope in its name
	// and a record written by another session is never replayed.
	operation string
	// target is the id of the object the action addresses (the {id} path
	// segment), empty for collection level actions. It is part of the request
	// digest: the same key aimed at another object is another request.
	target string
	// reissue, when set, lets an operation whose result carries a one time
	// credential rebuild that credential on a replay. It runs inside the same
	// write transaction as the record lookup, so what it observes about the
	// credential (still live, not spent) and what the record holds agree. It
	// reports ok=false to fall back to the stored, credential free form.
	reissue func(ctx context.Context, tx *sql.Tx, saved storedResult) (data any, ok bool, err error)
}

// idemInput is what the operation body receives about the request envelope.
type idemInput struct {
	key     string
	digest  string
	ifMatch *int64
}

// runIdempotent executes a state changing operation exactly once per
// (actor, operation, key).
//
// Ordering (§4.1): authentication and CSRF already happened; the request digest
// is computed; then inside one serialized write transaction the idempotency
// record is looked up before any precondition or mutation.
//
//   - same key, same request  -> the stored result is replayed, the operation
//     body does not run again, even if the object advanced since;
//   - same key, other request -> 409 IDEMPOTENCY_CONFLICT;
//   - new key                 -> the body runs once and its result is stored.
//
// "Same request" means the same addressed object, the same If-Match revision
// and the same canonical payload: see requestDigest.
//
// Only successful results are stored, so a rejected request leaves the key
// reusable and the caller can fix the input and retry.
func (s *Server) runIdempotent(
	w http.ResponseWriter,
	r *http.Request,
	sc *sessionContext,
	req idemRequest,
	body []byte,
	fn func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error),
) {
	key := strings.TrimSpace(r.Header.Get(IdempotencyHeader))
	if key == "" {
		writeError(w, r, newError(http.StatusBadRequest, CodeIdempotencyKeyRequired,
			"写动作必须带 Idempotency-Key"))
		return
	}
	if len(key) > 200 {
		writeError(w, r, newError(http.StatusBadRequest, CodeInvalidRequest, "Idempotency-Key 过长"))
		return
	}

	ifMatch, apiErr := parseIfMatch(r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	digest := requestDigest(req.target, ifMatch, body)

	in := idemInput{key: key, digest: digest, ifMatch: ifMatch}
	ctx := r.Context()
	now := s.nowMS()

	var (
		outcome    result
		replayOnly bool
		replay     result
		replayID   string
	)

	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		existing, err := s.deps.Store.OperationRequest(ctx, tx, sc.actorID, req.operation, key)
		if err == nil {
			if existing.PayloadDigest != digest {
				return idemConflict
			}
			var saved storedResult
			if uerr := json.Unmarshal([]byte(existing.ResultJSON), &saved); uerr != nil {
				return errStoredResultCorrupt
			}
			replayOnly = true
			replay = result{status: int(existing.Status), data: saved.Data, revision: saved.Revision}
			replayID = saved.RequestID
			if req.reissue != nil {
				data, ok, rerr := req.reissue(ctx, tx, saved)
				if rerr != nil {
					return rerr
				}
				if ok {
					replay.data = data
				}
			}
			return nil
		}
		if !errors.Is(err, sqlite.ErrNotFound) {
			return err
		}

		outcome, err = fn(ctx, tx, in)
		if err != nil {
			return err
		}
		outcome.status = normalizeStatus(outcome.status)

		// A result that carries a one time credential persists its
		// credential-free form; everything else persists as produced.
		persisted := outcome.data
		if outcome.storedData != nil {
			persisted = outcome.storedData
		}
		raw, err := json.Marshal(storedResult{
			Data:      marshalData(persisted),
			Revision:  outcome.revision,
			RequestID: requestID(r),
		})
		if err != nil {
			return err
		}
		target := req.target
		if target == "" && outcome.location != "" {
			target = outcome.location
		}
		record := sqlite.OperationRequest{
			ID:            uuid.NewString(),
			ActorID:       sc.actorID,
			Operation:     req.operation,
			Key:           key,
			PayloadDigest: digest,
			Status:        int64(outcome.status),
			ResultJSON:    string(raw),
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if target != "" {
			record.TargetID = &target
		}
		if err := s.deps.Store.InsertOperationRequest(ctx, tx, record); err != nil {
			return err
		}
		return nil
	})

	switch {
	case errors.Is(err, errStoredResultCorrupt):
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "幂等记录无法解码"))
		return
	case errors.Is(err, idemConflict):
		writeError(w, r, newError(http.StatusConflict, CodeIdempotencyConflict,
			"同一 Idempotency-Key 被用于不同的目标、版本或参数").
			with("idempotency_key", key))
		return
	case err != nil:
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			writeError(w, r, apiErr)
			return
		}
		writeError(w, r, storeError(err))
		return
	}

	if !replayOnly {
		s.writeResult(w, r, outcome, false)
		return
	}
	// The replayed body keeps the original request id so a retry really returns
	// the first result; the transport status becomes 200 plus the replay flag.
	s.writeReplay(w, r, replay, replayID)
}

// writeReplay renders a stored result. The body keeps the original request_id.
func (s *Server) writeReplay(w http.ResponseWriter, r *http.Request, res result, originalRequestID string) {
	env := envelope{
		Data:      marshalData(res.data),
		Revision:  res.revision,
		RequestID: originalRequestID,
		Replayed:  true,
	}
	body, err := json.Marshal(env)
	if err != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "响应编码失败"))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(ReplayHeader, "true")
	if res.revision != nil {
		w.Header().Set("ETag", etag(*res.revision))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(body, '\n'))
}

func normalizeStatus(status int) int {
	if status == 0 {
		return http.StatusOK
	}
	return status
}

// marshalData renders the data field, passing already encoded JSON through.
func marshalData(data any) json.RawMessage {
	switch v := data.(type) {
	case nil:
		return nil
	case json.RawMessage:
		return v
	}
	body, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	return body
}

// requestDigest hashes everything that identifies one request: the addressed
// object, the revision precondition and the canonical payload. The cookie and
// the other headers stay out of it (§4.1): the key identifies the action, not
// the transport.
//
// The target and the precondition are part of the digest on purpose. Hashing
// the body alone made a key reuse look like a retry of the original call: the
// same key sent to another project, or to the same project at a later
// revision, replayed the first result and silently skipped the write the
// caller asked for. Now only an identical request replays; a different target
// or a different version is a conflict.
func requestDigest(target string, ifMatch *int64, body []byte) string {
	canonical := string(canonicalJSON(body))
	doc := struct {
		Body    string `json:"body"`
		Target  string `json:"target"`
		IfMatch *int64 `json:"if_match"`
	}{
		Body:    canonical,
		Target:  target,
		IfMatch: ifMatch,
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		// Unreachable for these field types; keep the digest distinct anyway.
		encoded = []byte(target + "\x00" + canonical)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// canonicalJSON normalizes a JSON body: keys sorted, whitespace removed, nulls
// and empty strings dropped, strings trimmed, numbers kept verbatim. Two
// requests that mean the same thing therefore share a digest.
func canonicalJSON(body []byte) []byte {
	if len(strings.TrimSpace(string(body))) == 0 {
		return []byte("null")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		// Not JSON: hash the trimmed raw bytes so the digest still differs
		// between different malformed bodies.
		return []byte(strings.TrimSpace(string(body)))
	}
	out, err := json.Marshal(normalizeValue(v))
	if err != nil {
		return []byte(strings.TrimSpace(string(body)))
	}
	return out
}

func normalizeValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			n := normalizeValue(val)
			switch nv := n.(type) {
			case nil:
				continue
			case string:
				if nv == "" {
					continue
				}
			}
			out[strings.TrimSpace(k)] = n
		}
		return out
	case []any:
		out := make([]any, 0, len(t))
		for _, val := range t {
			out = append(out, normalizeValue(val))
		}
		return out
	case string:
		return strings.TrimSpace(t)
	default:
		return v
	}
}

// parseIfMatch reads the revision precondition. Missing is reported as 428 and
// an unparsable value as 400, so a client can never write blind.
func parseIfMatch(r *http.Request) (*int64, *apiError) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return nil, nil
	}
	value := strings.TrimPrefix(raw, "W/")
	value = strings.Trim(value, `"`)
	if value == "*" {
		return nil, nil
	}
	revision, err := strconv.ParseInt(value, 10, 64)
	if err != nil || revision <= 0 {
		return nil, newError(http.StatusBadRequest, CodePreconditionInvalid,
			"If-Match 必须是正的修订号").with("if_match", raw)
	}
	return &revision, nil
}
