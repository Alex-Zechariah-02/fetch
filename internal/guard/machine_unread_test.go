// What the model of machine_history_test.go forgives: one pass can evict files
// that the test never read, and only what such a file can hold may be missing.
// The test reads every file at rest after each action, so an eviction that it
// meets now explains what is missing now, and nothing that goes missing later.

package guard

import (
	"errors"
	"fmt"
	"testing"
)

// unseen is what the files evicted before the test read them took with them.
type unseen struct {
	files  map[string]bool // those files, by name
	fresh  bool            // one was met since the records were last counted
	notes  int             // refusals and outcomes whose records went with them
	losses uint64          // losses of this run without a record when the last one was met
}

// meet reports whether the records read name an evicted file that was never
// read and that no earlier call reported.
func (m *logModel) meet() bool {
	met := false
	for name := range m.evicted {
		if _, known := m.sizes[name]; !known && !m.unseen.files[name] {
			m.unseen.files[name], met = true, true
		}
	}
	return met
}

// find checks that each file read before is present or was evicted, and that
// the admission of each served request was read.
func (m *logModel) find(present map[string]bool) error {
	met := m.meet()
	m.unseen.fresh = m.unseen.fresh || met
	for name := range m.sizes {
		if present[name] {
			continue
		}
		if m.refuse {
			return fmt.Errorf("%s was deleted in refuse mode", name)
		}
		if !m.evicted[name] && !met {
			return fmt.Errorf("%s is gone without a log.evicted record", name)
		}
		m.evicted[name] = true
	}
	for id := range m.answered {
		if m.held[id] {
			continue
		}
		if !met {
			return fmt.Errorf("request %s was served without its record", id)
		}
		delete(m.answered, id)
	}
	return nil
}

// count checks that every refusal and outcome is written or counted as lost,
// with lost the losses of this run.
func (m *logModel) count(lost uint64) error {
	sum := m.losses()
	if sum > m.reported+lost {
		return fmt.Errorf("records report %d losses in this run, %d happened", sum-m.reported, lost)
	}
	got := m.written + int(m.lost+lost)
	if m.unseen.fresh {
		m.unseen.notes = max(m.unseen.notes, m.notes-got)
		m.unseen.losses = m.reported + lost - sum
		m.unseen.fresh = false
	}
	if got+m.unseen.notes != m.notes {
		return fmt.Errorf("%d refusals and outcomes written, %d counted as lost, %d in files evicted unread, want %d in all", m.written, m.lost+lost, m.unseen.notes, m.notes)
	}
	return nil
}

// ended checks that a run that stopped without an error recorded each of its
// losses. A file met only now can hold any of them.
func (m *logModel) ended(lost uint64) error {
	sum := m.losses()
	if sum > m.reported+lost || !m.unseen.fresh && m.reported+lost-sum > m.unseen.losses {
		return fmt.Errorf("the stop reported no error with %d of %d losses recorded", int64(sum)-int64(m.reported), lost)
	}
	return nil
}

// One unread eviction explains what is missing when it is met. A record, a
// file or a loss that goes missing afterwards needs an eviction of its own.
func TestUnreadEvictionExplainsNothingLater(t *testing.T) {
	t.Parallel()
	const known, later, first = "known.log", "later.log", "first.log"
	for name, tc := range map[string]struct {
		change func(m *logModel, present map[string]bool)
		lost   uint64
		want   bool // whether the model accepts it
	}{
		"nothing":            {func(*logModel, map[string]bool) {}, 0, true},
		"an admission":       {func(m *logModel, _ map[string]bool) { m.answered["late"] = true }, 0, false},
		"a file":             {func(_ *logModel, present map[string]bool) { delete(present, known) }, 0, false},
		"an outcome":         {func(m *logModel, _ map[string]bool) { m.notes++ }, 0, false},
		"a loss at the stop": {func(m *logModel, _ map[string]bool) { m.notes++ }, 1, false},
		"another unread file": {func(m *logModel, present map[string]bool) {
			m.answered["late"] = true
			m.notes++
			delete(present, known)
			m.evicted[later] = true
		}, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, present := newLogModel(false, 0), map[string]bool{known: true}
			m.sizes[known] = stateLimit
			m.answered["early"] = true
			m.notes = 1
			m.evicted[first] = true
			if err := errors.Join(m.find(present), m.count(0)); err != nil {
				t.Fatalf("the losses of an unread file: %v", err)
			}
			tc.change(&m, present)
			if err := errors.Join(m.find(present), m.count(tc.lost), m.ended(tc.lost)); (err == nil) != tc.want {
				t.Errorf("after the file was met: %v, want accepted %t", err, tc.want)
			}
		})
	}
}
