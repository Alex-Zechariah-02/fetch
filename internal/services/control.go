// The control listener of a service: its receipts, its state with a digest,
// and a reset to the seed, each recorded in the service's log; with
// built-in protection also the blocked list and the guard's counters.

package services

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

type State struct {
	Service  string          `json:"service"`
	Version  string          `json:"version"`
	Instance string          `json:"instance"`
	SHA256   string          `json:"sha256"`
	Data     json.RawMessage `json:"data"`
}

// state encodes the data under the read lock (the snapshot is the live data,
// which only a writer changes) and hashes it after.
func (s *Service) state() (State, error) {
	s.mu.RLock()
	data, err := json.Marshal(s.data.snapshot())
	s.mu.RUnlock()
	if err != nil {
		return State{}, err
	}
	sum := sha256.Sum256(data)
	return State{s.name, "fetch-1", s.instance, hex.EncodeToString(sum[:]), data}, nil
}

// answerState writes the state, or 500 and a log line when it cannot be encoded.
func (s *Service) answerState(w http.ResponseWriter) {
	state, err := s.state()
	if err != nil {
		s.log.Error("state not encoded", "error", err)
		writeJSON(w, failure(http.StatusInternalServerError, "internal_error", "The state could not be encoded.", ""))
		return
	}
	writeJSON(w, result{status: http.StatusOK, body: state})
}

// answerReceipts writes the receipts, or the counts in measurement mode,
// encoded after the records lock is released.
func (s *Service) answerReceipts(w http.ResponseWriter) {
	s.records.Lock()
	if s.counts != nil {
		encoded, err := json.Marshal(s.counts)
		s.records.Unlock()
		if err != nil {
			writeJSON(w, failure(http.StatusInternalServerError, "internal_error", "The counts could not be encoded.", ""))
			return
		}
		writeJSON(w, result{status: http.StatusOK, encoded: encoded})
		return
	}
	s.records.Unlock()
	receipts, dropped := s.kept()
	writeJSON(w, result{status: http.StatusOK, body: map[string]any{"service": s.name, "instance": s.instance, "receipts": receipts, "dropped": dropped}})
}

// The control paths Control serves: PUT BlockedPath replaces the guard's
// blocked list, GET StatePath reads the data digest and POST ResetPath
// restores the seed.
const (
	BlockedPath = "/blocked"
	StatePath   = "/state"
	ResetPath   = "/reset"
)

func (s *Service) Control(secret []byte) http.Handler {
	secret = slices.Clone(secret)
	valid := len(secret) >= minSecret && len(secret) <= maxSecret
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(serviceHeader, s.name)
		values := r.Header.Values("Authorization")
		if !valid || len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), append([]byte("Bearer "), secret...)) != 1 {
			writeJSON(w, failure(http.StatusUnauthorized, "unauthenticated", "Control authentication is required.", ""))
			return
		}
		switch {
		case r.Method == http.MethodPut && r.URL.Path == BlockedPath && s.guard != nil:
			s.guard.Blocked(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/guard" && s.guard != nil:
			s.guard.Status(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/receipts":
			s.answerReceipts(w)
		case r.Method == http.MethodGet && r.URL.Path == StatePath:
			s.answerState(w)
		case r.Method == http.MethodPost && r.URL.Path == ResetPath:
			// The receipts go with the data, so the service's log keeps the
			// record of the reset.
			answers := s.reset(r.Context())
			s.log.Warn("reset to the seed; data and receipts cleared", "answers", answers, "from", r.RemoteAddr)
			s.answerState(w)
		default:
			writeJSON(w, notFound())
		}
	})
}

func (s *Service) reset(ctx context.Context) int {
	d, owner := s.data.(*orders)
	deadline := time.Now().Add(cleanupTimeout)
	if owner {
		d.retirement.Lock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var owned []string
	if owner {
		owned = d.owned()
	}
	answers := s.clear()
	s.data.reset()
	if owner {
		d.retirement.Unlock()
		d.settle(ctx, owned, deadline)
	}
	return answers
}
