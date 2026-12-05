// The demo command's policies and inputs: the demonstration policy matches
// the Fetch baseline, the first policy denies everything, only seeded-style
// subjects are accepted and up reads the enrolment secret it was given.

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// decoded is the part of a policy document these tests compare.
type decoded struct {
	Upstreams []struct {
		ID   string `json:"id"`
		Dial string `json:"dial"`
	} `json:"upstreams"`
	Operations []struct {
		ID     string `json:"id"`
		API    string `json:"api"`
		Method string `json:"method"`
		Target string `json:"target"`
		Access string `json:"access"`
		Auth   string `json:"auth"`
	} `json:"operations"`
	Permits []struct {
		Role      string `json:"role"`
		Operation string `json:"operation"`
	} `json:"permits"`
	SchemaVersion int `json:"schema_version"`
}

func decode(t *testing.T, policy map[string]any) decoded {
	t.Helper()
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	var d decoded
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// The demonstration policy matches the Fetch baseline: the same
// operations, each permitted to exactly the roles the catalogue intends, the
// same token roles and permits, one upstream per service at the address the
// run command starts it on, and the website's upstream last.
func TestBaselineMatchesCatalogue(t *testing.T) {
	checkFetchBaseline(t)
	p := decode(t, baselinePolicy())
	if _, exists := baselinePolicy()["subjects"]; exists {
		t.Fatal("v4 contains policy membership")
	}
	for i, service := range fetchServices {
		if p.Upstreams[i].ID != service.name+"-svc" || p.Upstreams[i].Dial != service.listen {
			t.Errorf("upstream %d does not match its service", i)
		}
	}
	if site := p.Upstreams[len(p.Upstreams)-1]; len(p.Upstreams) != len(fetchServices)+1 || site.ID != "web-svc" || site.Dial != siteListen {
		t.Errorf("the website upstream: %+v", p.Upstreams)
	}
}

// The first policy must deny everything: every operation denied, no permits
// and no subjects, and otherwise the same operations as the baseline.
func TestDenyAllDeniesEverything(t *testing.T) {
	baseline := baselinePolicy()
	p := decode(t, denyAll(baseline))
	if _, exists := denyAll(baseline)["subjects"]; exists || len(p.Permits) != 0 {
		t.Errorf("deny-all grants or contains removed membership: %+v", p)
	}
	if count := len(decode(t, baseline).Operations); len(p.Operations) != count || len(p.Operations) == 0 {
		t.Fatalf("deny-all has %d operations, baseline %d", len(p.Operations), count)
	}
	for _, op := range p.Operations {
		if op.Access != "deny" {
			t.Errorf("%s access %s", op.ID, op.Access)
		}
	}
	if decode(t, baseline).Operations[0].Access != "allow" {
		t.Error("deriving the deny-all policy changed the baseline")
	}
}

func TestValidSubject(t *testing.T) {
	for subject, want := range map[string]bool{
		"staff-01":                              true,
		"":                                      false,
		"has space":                             false,
		"tab\there":                             false,
		strings.Repeat("a", guard.MaxSubject+1): false,
		"é":                                     false,
		"x" + string(rune(0x7f)):                false,
		strings.Repeat("a", guard.MaxSubject):   true,
	} {
		if guard.SubjectID(subject) != want {
			t.Errorf("guard.SubjectID(%q) = %v", subject, !want)
		}
	}
}

// up reads the enrolment secret from the line the gateway's install command
// prints, and only for the administrator it installed.
func TestEnrolmentSecret(t *testing.T) {
	install := "installed C:\\demo\\state.db (installation 0011, mode bootstrap_locked)\n" +
		"enrolment secret for root, valid until 2026-10-27T10:00:00Z: abc123secret\n"
	if secret, err := enrolmentSecret(install); err != nil || secret != "abc123secret" {
		t.Errorf("enrolmentSecret read another secret or failed: %v", err)
	}
	for i, output := range []string{
		"",
		"enrolment secret for rooted, valid until 2026-10-27T10:00:00Z: other\n",
		"enrolment secret for root, valid until 2026-10-27T10:00:00Z: \n",
	} {
		if _, err := enrolmentSecret(output); err == nil {
			t.Errorf("enrolmentSecret accepted case %d, want an error", i)
		}
	}
}
