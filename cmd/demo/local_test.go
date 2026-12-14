// demo block -local: every API is offered the blocked list even after one
// refuses it, and each refusal is named.

package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

func TestLocalBlockedReplacementPersistsForOnlyItsService(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), localFolder)
	files, err := localFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareOnce(dir, files); err != nil {
		t.Fatal(err)
	}
	replace := func(api, list string) {
		t.Helper()
		g, err := guard.New(t.Context(), guard.Config{
			Dir: filepath.Join(dir, api),
			API: api,
			Operations: []guard.Operation{
				{ID: api, API: api, Method: http.MethodGet, Target: "/" + api, Count: 2, Window: time.Minute},
			},
		})
		if err != nil {
			t.Fatalf("%s lacks its own built-in protection settings: %v", api, err)
		}
		defer g.Close()
		reply := httptest.NewRecorder()
		g.Blocked(reply, httptest.NewRequest(http.MethodPut, "/blocked", strings.NewReader(list)))
		if reply.Code != http.StatusNoContent {
			t.Fatalf("%s refused its blocked list with status %d", api, reply.Code)
		}
	}
	replace("orders", `["customer-1"]`)
	replace("inventory", `["customer-2"]`)
	for name, want := range map[string]string{
		filepath.Join("orders", guard.BlockedFile):    `["customer-1"]`,
		filepath.Join("inventory", guard.BlockedFile): `["customer-2"]`,
		guard.BlockedFile: "[]",
	} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || strings.TrimSpace(string(data)) != want {
			t.Errorf("%s has %q and error %v, want %q", name, data, err, want)
		}
	}
}

func TestPutBlockedTriesEveryService(t *testing.T) {
	t.Parallel()
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer refusing.Close()
	var taken atomic.Int32
	taking := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer s" {
			taken.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer taking.Close()
	services := []demoService{
		{name: "first", control: strings.TrimPrefix(refusing.URL, "http://")},
		{name: "second", control: strings.TrimPrefix(taking.URL, "http://")},
		{name: "third", control: strings.TrimPrefix(refusing.URL, "http://")},
	}
	err := putBlocked(services, []byte("[]"), "s")
	if err == nil {
		t.Fatal("refused lists were reported as updated")
	}
	if taken.Load() != 1 {
		t.Fatalf("the API after a refusal got %d lists, want 1", taken.Load())
	}
	var failure *blockedFailure
	for _, name := range []string{"first", "third"} {
		if !errors.As(err, &failure) || !slices.Contains(failure.services, name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
	if !errors.As(err, &failure) || slices.Contains(failure.services, "second") {
		t.Errorf("error %q names the API that took the list", err)
	}
}
