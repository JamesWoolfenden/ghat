package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- finding 1: an index entry that lost its digest must not hide a moved version.

func TestVerifyHelm_DigestStrippedFromIndexIsMoved(t *testing.T) {
	for _, digest := range []string{"", "not-a-digest", "sha256:abc"} {
		root := vhLock(t, "app")
		orig := helmIndexFetch
		helmIndexFetch = func(string) (*helmIndex, error) {
			return &helmIndex{Entries: map[string][]helmIndexEntry{"app": {{Version: "1.0.0", Digest: digest}}}}, nil
		}
		got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
		helmIndexFetch = orig
		if len(got) != 1 || got[0].Check != CheckMovedTag || got[0].Severity != SeverityError {
			t.Fatalf("digest %q: want one moved-tag error, got %+v", digest, got)
		}
		if !strings.Contains(got[0].Detail, "no longer carries a digest") {
			t.Errorf("digest %q: detail not accurate: %q", digest, got[0].Detail)
		}
	}
}

func TestVerifyHelm_AbsentVersionStaysNote(t *testing.T) {
	root := vhLock(t, "app")
	orig := helmIndexFetch
	// The chart exists, but only at another version.
	helmIndexFetch = func(string) (*helmIndex, error) {
		return &helmIndex{Entries: map[string][]helmIndexEntry{"app": {{Version: "2.0.0", Digest: vhNew}}}}, nil
	}
	t.Cleanup(func() { helmIndexFetch = orig })
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 1 || got[0].Check != CheckLookupFailed || got[0].Severity != SeverityNote ||
		!strings.Contains(got[0].Detail, "is not in the repository index") {
		t.Fatalf("want the existing not-in-index note, got %+v", got)
	}
}

// --- finding 3: query-string and fragment credentials.

func TestHelmLockRepoOK_RejectsQueryAndFragment(t *testing.T) {
	if !helmLockRepoOK("https://charts.example.com/charts") {
		t.Fatal("control: a clean https repository must be eligible")
	}
	for _, r := range []string{"https://charts.example.com/charts?token=SECRET", "https://charts.example.com/charts#frag", "https://charts.example.com/charts?"} {
		if helmLockRepoOK(r) {
			t.Errorf("%s must not be eligible", r)
		}
	}
}

func TestRecordHelmLock_QueryCredentialsNeverFetchedOrLogged(t *testing.T) {
	s := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s)
	buf := captureLog(t)
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com/charts?token=SECRET", "app", "1.0.0")})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if s.calls != 0 {
		t.Errorf("fetched %v for a repository with a query string", s.repos)
	}
	if strings.Contains(buf.String(), "SECRET") {
		t.Errorf("secret logged: %s", buf.String())
	}
	if _, err := os.Stat(lock); err == nil {
		t.Errorf("lock written for an ineligible repository:\n%s", readFile(t, lock))
	}

	// Positive control: the same setup with a clean repository is recorded.
	s2 := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s2)
	f2, lock2 := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com/charts", "app", "1.0.0")})
	if err := f2.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if s2.calls != 1 || !strings.Contains(readFile(t, lock2), "chart: app") {
		t.Errorf("control not recorded: calls=%d", s2.calls)
	}
}

// --- finding 5: duplicate lock keys.

func writeRawLock(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, filepath.FromSlash(HelmLockFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func lockEntryYAML(repo, chart, version, hex string) string {
	return "  - repository: " + repo + "\n    chart: " + chart + "\n    version: " + version + "\n    digest: sha256:" + hex + "\n"
}

func TestLoadHelmLock_RejectsDuplicateKeys(t *testing.T) {
	other := strings.Repeat("b", 64)
	// Control: distinct versions load.
	ok := writeRawLock(t, "charts:\n"+lockEntryYAML("https://charts.example.com", "app", "1.0.0", lockHex)+lockEntryYAML("https://charts.example.com", "app", "1.0.1", other))
	if _, err := LoadHelmLock(ok); err != nil {
		t.Fatalf("control: distinct versions must load: %v", err)
	}
	cases := map[string]string{
		"digest differs":    lockEntryYAML("https://charts.example.com", "app", "1.0.0", lockHex) + lockEntryYAML("https://charts.example.com", "app", "1.0.0", other),
		"case and trailing": lockEntryYAML("https://charts.example.com", "app", "1.0.0", lockHex) + lockEntryYAML("HTTPS://Charts.Example.com/", "app", "1.0.0", other),
	}
	for name, body := range cases {
		_, err := LoadHelmLock(writeRawLock(t, "charts:\n"+body))
		if err == nil {
			t.Errorf("%s: duplicate key accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), "app") || !strings.Contains(err.Error(), "1.0.0") {
			t.Errorf("%s: error should name chart and version: %v", name, err)
		}
		if strings.Contains(strings.ToLower(err.Error()), "charts.example.com") {
			t.Errorf("%s: error leaks the repository: %v", name, err)
		}
	}
}

// --- finding 6: slice-1 audit must not echo credentials.

func TestFindHelmSources_PlainHTTPRedactsCredentials(t *testing.T) {
	y := "dependencies:\n  - name: pg\n    version: 1.0.0\n    repository: http://user:hunter2@charts.example.com/stable?token=SECRET#frag\n"
	got := helmFindings("Chart.yaml", y, "charts.example.com")
	if len(got) == 0 {
		t.Fatal("no findings: control failed, the http:// RISK must still be reported")
	}
	var risk bool
	for _, g := range got {
		for _, bad := range []string{"hunter2", "user:", "SECRET", "frag"} {
			if strings.Contains(g.String(), bad) {
				t.Errorf("message leaks %q: %s", bad, g.String())
			}
		}
		if g.Risk && strings.Contains(g.String(), "http://charts.example.com/stable") {
			risk = true
		}
	}
	if !risk {
		t.Errorf("RISK should still name the redacted repository: %v", got)
	}
}

// --- finding 4: the network guard.

func TestNetworkGuard_FailsUnstubbedFetch(t *testing.T) {
	_, err := helmIndexFetch("https://guard.example.com/charts")
	if err == nil || !strings.Contains(err.Error(), "unstubbed network request in test") {
		t.Fatalf("want the guard error, got %v", err)
	}
	// Consume the record so this deliberate probe does not fail the run.
	if reqs := takeUnstubbedRequests(); len(reqs) != 1 || !strings.Contains(reqs[0], "guard.example.com") {
		t.Errorf("request not recorded: %v", reqs)
	}
	// Control: a stubbed fetch records nothing.
	stubHelmIndex(t, &indexStub{digest: "sha256:" + lockHex})
	if _, err := helmIndexFetch("https://guard.example.com/charts"); err != nil {
		t.Fatal(err)
	}
	if reqs := takeUnstubbedRequests(); len(reqs) != 0 {
		t.Errorf("stubbed fetch hit the network guard: %v", reqs)
	}
}
