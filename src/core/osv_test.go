package core

import (
	"encoding/json"
	"net/http"
	"testing"
)

func osvServer(t *testing.T, vulns string, hits *int) {
	t.Helper()
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		*hits++
		var q struct {
			Package struct{ Name, Ecosystem string }
			Version string
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Package.Ecosystem != "GitHub Actions" || q.Package.Name != "actions/checkout" || q.Version != "4.0.0" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(vulns))
	})
}

func TestActionAdvisories(t *testing.T) {
	hits := 0
	osvServer(t, `{"vulns":[{"id":"GHSA-xxxx-yyyy-zzzz","summary":"bad"}]}`, &hits)

	ids, err := actionAdvisories("actions/checkout", "v4.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "GHSA-xxxx-yyyy-zzzz" {
		t.Fatalf("ids = %v", ids)
	}

	ids, err = actionAdvisories("actions/checkout", "v3.0.0")
	if err != nil || len(ids) != 0 {
		t.Fatalf("unaffected version: ids=%v err=%v", ids, err)
	}
}

func TestActionAdvisoriesErrorsAreReturned(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) })
	if _, err := actionAdvisories("actions/checkout", "v4.0.0"); err == nil {
		t.Fatal("expected error on 500")
	}
}

func TestActionAdvisoriesSkipsUnversionedRefs(t *testing.T) {
	hits := 0
	osvServer(t, `{"vulns":[{"id":"X"}]}`, &hits)
	for _, ref := range []string{"", "main", "master"} {
		ids, err := actionAdvisories("actions/checkout", ref)
		if err != nil || len(ids) != 0 {
			t.Fatalf("ref %q: ids=%v err=%v", ref, ids, err)
		}
	}
	if hits != 0 {
		t.Fatalf("OSV queried %d times for non-version refs", hits)
	}
}

func TestEffectiveDays(t *testing.T) {
	hits := 0
	osvServer(t, `{"vulns":[{"id":"GHSA-aaaa-bbbb-cccc"}]}`, &hits)
	seven := uint(7)

	if got := effectiveDays("actions/checkout", "v4.0.0", &seven); got == nil || *got != 0 {
		t.Fatalf("affected pin should lift the cooldown, got %v", got)
	}
	if got := effectiveDays("actions/checkout", "v3.0.0", &seven); got == nil || *got != 7 {
		t.Fatalf("unaffected pin should keep the cooldown, got %v", got)
	}
	zero := uint(0)
	before := hits
	if got := effectiveDays("actions/checkout", "v4.0.0", &zero); *got != 0 || hits != before {
		t.Fatal("no cooldown means no lookup")
	}
	if got := effectiveDays("actions/checkout", "v4.0.0", nil); got != nil {
		t.Fatal("nil days must stay nil")
	}
}

func TestEffectiveDaysKeepsCooldownWhenOSVDown(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) })
	seven := uint(7)
	if got := effectiveDays("actions/checkout", "v4.0.0", &seven); *got != 7 {
		t.Fatalf("got %d, want 7", *got)
	}
}
