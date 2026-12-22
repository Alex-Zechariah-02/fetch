// The /guard answer names every archive member the archiver publishes.

package guard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStatusNamesArchiveMembers(t *testing.T) {
	t.Parallel()
	l, _ := archived(t, small(Storage{}))
	defer l.close()
	g := &Guard{api: "orders", log: l, limiter: newLimiter()}
	empty := map[string]bool{}
	g.blocked.Store(&empty)
	w := httptest.NewRecorder()
	g.Status(w, httptest.NewRequest(http.MethodGet, "/guard", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /guard answered %d", w.Code)
	}
	var answer map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"log_archive_ok", "log_archive_bytes", "log_archive_budget_bytes",
		"log_pending_files", "log_free_bytes", "log_reserve_bytes",
		"log_evictions", "log_pressure_evictions",
	} {
		if _, ok := answer[name]; !ok {
			t.Errorf("the status answer has no %s", name)
		}
	}
	free, ok := answer["log_free_bytes"].(map[string]any)
	if !ok {
		t.Fatal("log_free_bytes is not an object")
	}
	for _, disk := range []string{"log", "archive"} {
		if _, ok := free[disk]; !ok {
			t.Errorf("log_free_bytes has no %s", disk)
		}
	}
}
