// One request to a service: the caller's key or gateway assertion, the body
// read only for a method that takes one, the operation table, the handler
// under the service lock, the answer encoded after it, the receipt, and the
// write.

package services

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// serviceHeader names the answering service on every answer.
const serviceHeader = "X-Service"

// internalErrorJSON is the encoded internal_error answer, for when encode
// itself fails.
const internalErrorJSON = `{"error":"internal_error","message":"The service could not form its answer."}`

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	arrival := s.resets.Load()
	w.Header().Set(serviceHeader, s.name)
	trust := s.classify(r)
	admitted := s.admitBody(w, r, trust)
	res, resets := s.decide(r, trust, admitted, arrival)
	// Encoded after the lock is released: every answer body holds copies of
	// the service's values (structs, and slices no later change writes
	// within their length), never the live maps or lists themselves.
	encoded, err := res.encode()
	if err != nil {
		s.log.Error("answer not encoded", "path", r.URL.Path, "error", err)
		res = failure(http.StatusInternalServerError, "internal_error", "The service could not form its answer.", "")
		encoded = []byte(internalErrorJSON)
	}
	s.note(r, res, len(admitted.body), trust, resets)
	write(w, res, encoded)
}

type refusal uint8

const (
	refusalNone refusal = iota
	refusalKey
	refusalPermission
	refusalAssertion
)

type classification struct {
	internal bool
	refusal  refusal
}

type admission struct {
	body      []byte
	err       error
	takesBody bool
	declared  bool
}

func (s *Service) classify(r *http.Request) classification {
	internal := isInternal(r.URL.Path)
	caller, known := s.caller(r)
	// Calls between services carry the caller's key, not an assertion. The
	// signature is checked before the service lock is taken.
	login := s.name == "accounts" && r.URL.Path == loginPath
	verdict := refusalNone
	switch {
	case internal && !known:
		verdict = refusalKey
	// A known caller still reaches only the internal endpoints it uses.
	case internal && known && !permitted(caller, r.Method, r.URL.Path):
		verdict = refusalPermission
	case s.gateway != nil && !internal && !login && !s.gateway.check(r, time.Now()):
		verdict = refusalAssertion
	}
	return classification{internal: internal, refusal: verdict}
}

// Only a method that takes a body has it read; any other is refused on
// its declared body without reading it.
func (s *Service) admitBody(w http.ResponseWriter, r *http.Request, trust classification) admission {
	admitted := admission{
		takesBody: r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodPut,
		declared:  r.ContentLength != 0 || len(r.TransferEncoding) > 0,
	}
	if trust.refusal != refusalNone || !admitted.takesBody {
		if admitted.declared {
			w.Header().Set("Connection", "close")
		}
		return admitted
	}
	admitted.body, admitted.err = io.ReadAll(http.MaxBytesReader(w, r.Body, s.bodyCap))
	return admitted
}

// decide answers the request and returns the reset count it was answered
// under: a refusal is counted from its arrival, a handled request from the
// start of its handler.
func (s *Service) decide(r *http.Request, trust classification, admitted admission, arrival uint64) (result, uint64) {
	var tooLarge *http.MaxBytesError
	switch {
	case trust.refusal == refusalKey:
		return failure(http.StatusUnauthorized, "service_key_required", "A service key is required.", ""), arrival
	case trust.refusal == refusalPermission:
		return failure(http.StatusForbidden, "service_not_permitted", "This service may not make that call.", ""), arrival
	case trust.refusal == refusalAssertion:
		return failure(http.StatusUnauthorized, "gateway_assertion_required", "A valid gateway assertion is required.", ""), arrival
	case errors.As(admitted.err, &tooLarge):
		return failure(http.StatusRequestEntityTooLarge, "payload_too_large", "The request body is too large.", ""), arrival
	case admitted.err != nil:
		return failure(http.StatusBadRequest, "invalid_request", "The request body could not be read.", ""), arrival
	case !admitted.takesBody && admitted.declared:
		return failure(http.StatusBadRequest, "invalid_request", "This operation accepts no request body.", ""), arrival
	case r.Method != http.MethodGet && r.Method != http.MethodHead && r.URL.RawQuery != "":
		return invalidQuery(), arrival
	case !trust.internal && !routed(s.name, r.Method, r.URL.Path):
		return notFound(), arrival
	default:
		return s.handle(r, admitted.body, requestID(r, trust))
	}
}

// handle runs the resource's handler under the service lock: shared for a
// read, exclusive for a change. The reset count is read before the handler
// runs: a reset during an outside call of the handler makes the count old,
// and the request's receipt is dropped with the old data. id goes with the
// calls the handler makes to other services.
func (s *Service) handle(r *http.Request, body []byte, id string) (result, uint64) {
	shared := r.Method == http.MethodGet || r.Method == http.MethodHead
	if shared {
		s.mu.RLock()
		defer s.mu.RUnlock()
	} else {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	resets := s.resets.Load()
	ctx := context.WithValue(r.Context(), sharedLock{}, shared)
	if id != "" {
		ctx = context.WithValue(ctx, causeKey{}, id)
	}
	res := s.data.handle(r.WithContext(ctx), body)
	return res, resets
}

// note keeps the request's receipt, or its count in measurement mode,
// unless a reset since resets cleared the data the request was answered from.
func (s *Service) note(r *http.Request, res result, bodyBytes int, trust classification, resets uint64) {
	s.records.Lock()
	defer s.records.Unlock()
	if resets != s.resets.Load() {
		return
	}
	if s.counts != nil {
		s.counts.Total++
		s.counts.ByStatus[res.status]++
		return
	}
	const maxMethod = 32
	// Each value is cut to these lengths, so no request can grow one receipt:
	// the gateway sends at most the five roles (42 bytes) and a generation ID
	// that names its overrides.
	s.keep(Receipt{Time: time.Now().UTC(), RequestID: requestID(r, trust), Generation: bounded(r.Header.Get(policy.GenerationHeader), 256), Method: bounded(r.Method, maxMethod), Target: bounded(r.URL.EscapedPath(), 512), Status: res.status, Effect: res.effect, Authorization: r.Header.Get("Authorization") != "", Subject: bounded(r.Header.Get(policy.SubjectHeader), 128), Roles: bounded(r.Header.Get(policy.RolesHeader), 64), BodyBytes: bodyBytes, Internal: trust.internal})
}

// requestHeader carries the ID that the gateway or the guard gave a request,
// and on an internal call the ID of the request that caused it.
const requestHeader = "X-Request-Id"

// requestID is the ID r's receipt and its calls to other services carry. An
// internal call without a service's key names none: anyone could have sent it.
func requestID(r *http.Request, trust classification) string {
	if trust.refusal == refusalKey {
		return ""
	}
	return bounded(r.Header.Get(requestHeader), 128)
}

// causeKey is the context key of the ID of the request being handled.
type causeKey struct{}

// bounded cuts a header copied into a receipt, so no caller grows the receipts.
func bounded(value string, n int) string {
	if len(value) > n {
		return value[:n]
	}
	return value
}

func writeJSON(w http.ResponseWriter, res result) {
	encoded, err := res.encode()
	if err != nil {
		res = failure(http.StatusInternalServerError, "internal_error", "The service could not form its answer.", "")
		encoded = []byte(internalErrorJSON)
	}
	write(w, res, encoded)
}

// write sends an answer that is already encoded as JSON, then a newline as
// a second write, so a large answer is never copied to append it.
func write(w http.ResponseWriter, res result, encoded []byte) {
	guard.JSONHeaders(w.Header())
	if res.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(res.retryAfter))
	}
	w.WriteHeader(res.status)
	// #nosec G705 -- JSON sent with nosniff
	if _, err := w.Write(encoded); err != nil {
		return
	}
	// #nosec G104 -- a failed write means the client left after the status
	if _, err := io.WriteString(w, newline); err != nil {
		return
	}
}

const newline = "\n"
