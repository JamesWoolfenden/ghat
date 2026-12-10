package core

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// cooldownAPI serves tags v1.0.0 (60d old), v1.1.0 (10d old), v1.2.0 (1d old)
// and a v2.0.0-rc1 (1d old) for owner/repo.
func cooldownAPI(t *testing.T) {
	t.Helper()
	age := map[string]int{"sha100": 60, "sha110": 10, "sha120": 1, "sharc1": 1}
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/owner/repo/tags":
			_, _ = fmt.Fprint(w, `[
			 {"name":"v1.2.0","commit":{"sha":"sha120"}},
			 {"name":"v2.0.0-rc1","commit":{"sha":"sharc1"}},
			 {"name":"v1.1.0","commit":{"sha":"sha110"}},
			 {"name":"v1.0.0","commit":{"sha":"sha100"}}]`)
		case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/commits/"):
			sha := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/commits/")
			d, ok := age[sha]
			if !ok {
				http.NotFound(w, r)
				return
			}
			when := time.Now().Add(-time.Duration(d) * 24 * time.Hour).UTC().Format(time.RFC3339)
			_, _ = fmt.Fprintf(w, `{"commit":{"committer":{"date":%q}}}`, when)
		default:
			http.NotFound(w, r)
		}
	})
}

func TestGetLatestTagBefore(t *testing.T) {
	cooldownAPI(t)

	cases := []struct {
		days uint
		want string
	}{
		{0, "v1.2.0"}, // no cooldown: plain latest
		{3, "v1.1.0"}, // 1-day-old v1.2.0 is too fresh
		{30, "v1.0.0"},
	}
	for _, c := range cases {
		got, err := GetLatestTagBefore("owner/repo", "", c.days)
		if err != nil {
			t.Fatalf("days=%d: %v", c.days, err)
		}
		if name := got.(map[string]any)["name"]; name != c.want {
			t.Errorf("days=%d: got %v, want %s", c.days, name, c.want)
		}
	}

	if _, err := GetLatestTagBefore("owner/repo", "", 90); err == nil {
		t.Error("expected an error when every tag is inside the cooldown")
	}
}

func TestGetLatestTagBeforeSkipsWhenDateUnknown(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/owner/repo/tags" {
			_, _ = fmt.Fprint(w, `[{"name":"v1.0.0","commit":{"sha":"x"}}]`)
			return
		}
		http.NotFound(w, r)
	})
	if _, err := GetLatestTagBefore("owner/repo", "", 7); err == nil {
		t.Fatal("must not pin the newest tag when its date cannot be found")
	}
}

func TestFlagsLatestTagHonoursDays(t *testing.T) {
	cooldownAPI(t)
	three := uint(3)
	f := &Flags{Days: &three}
	got, err := f.latestTag("owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	if got.(map[string]any)["name"] != "v1.1.0" {
		t.Fatalf("got %v", got)
	}
	f = &Flags{}
	got, err = f.latestTag("owner/repo")
	if err != nil || got.(map[string]any)["name"] != "v1.2.0" {
		t.Fatalf("nil Days should give plain latest: %v %v", got, err)
	}
}

func TestGetLatestProviderVersionBefore(t *testing.T) {
	day := func(n int) string {
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/providers/hashicorp/aws" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprintf(w, `{"included":[
		 {"attributes":{"version":"5.0.0","published-at":%q}},
		 {"attributes":{"version":"5.1.0","published-at":%q}},
		 {"attributes":{"version":"5.2.0","published-at":%q}},
		 {"attributes":{"version":"6.0.0-beta1","published-at":%q}},
		 {"attributes":{"version":"5.3.0","published-at":"garbage"}}]}`, day(90), day(10), day(1), day(20))
	})
	for _, c := range []struct {
		days uint
		want string
	}{{3, "5.1.0"}, {30, "5.0.0"}} {
		got, err := getLatestProviderVersionBefore("hashicorp", "aws", c.days)
		if err != nil || got != c.want {
			t.Errorf("days=%d: got %q err=%v, want %s", c.days, got, err, c.want)
		}
	}
	if _, err := getLatestProviderVersionBefore("hashicorp", "aws", 365); err == nil {
		t.Error("expected an error when every version is inside the cooldown")
	}
}

func TestPickTagBefore(t *testing.T) {
	age := map[string]int{"3.20": 60, "3.21": 10, "3.22": 1}
	old := imageCreatedFunc
	t.Cleanup(func() { imageCreatedFunc = old })
	imageCreatedFunc = func(_ ImageReference, tag string) (time.Time, error) {
		d, ok := age[tag]
		if !ok {
			return time.Time{}, fmt.Errorf("no such tag")
		}
		return time.Now().Add(-time.Duration(d) * 24 * time.Hour), nil
	}
	ref := ImageReference{Repository: "library/alpine"}
	tags := []string{"3.20", "3.21", "3.22"}

	if got := pickTagBefore(ref, tags, 3); got != "3.21" {
		t.Errorf("got %q, want 3.21", got)
	}
	if got := pickTagBefore(ref, tags, 365); got != "" {
		t.Errorf("all tags too fresh: got %q, want empty", got)
	}
	if got := pickTagBefore(ref, []string{"3.99"}, 3); got != "" {
		t.Errorf("undatable tag must not be picked: got %q", got)
	}
}
