package core

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	upstreamSHA = "11111111111111111111111111111111111111aa"
	forkSHA     = "22222222222222222222222222222222222222bb"
	otherSHA    = "33333333333333333333333333333333333333cc"
)

// fakeGitHub points the package HTTP client at a test server for the test.
func fakeGitHub(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	old := _httpClient.Load()
	_httpClient.Store(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
		return http.DefaultTransport.RoundTrip(r)
	})})
	t.Cleanup(func() { _httpClient.Store(old) })
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// upstreamAPI serves actions/checkout where tag v4.2.2 → upstreamSHA and the
// default branch contains upstreamSHA; forkSHA is unknown to compare.
func upstreamAPI(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/git/ref/tags/v4.2.2"), strings.HasSuffix(r.URL.Path, "/git/refs/tags/v4.2.2"):
		_, _ = w.Write([]byte(`{"object":{"type":"commit","sha":"` + upstreamSHA + `"}}`))
	case strings.Contains(r.URL.Path, "/compare/main..."+upstreamSHA):
		_, _ = w.Write([]byte(`{"status":"behind"}`))
	case strings.Contains(r.URL.Path, "/compare/main..."+otherSHA):
		_, _ = w.Write([]byte(`{"status":"diverged"}`))
	default:
		http.NotFound(w, r)
	}
}

func TestCheckPinComment(t *testing.T) {
	fakeGitHub(t, upstreamAPI)
	d := dep{owner: "actions", repo: "checkout"}

	tests := []struct {
		name string
		sha  string
		tag  string
		want checkOutcome
	}{
		{"correct comment", upstreamSHA, "v4.2.2", checkPass},
		{"fork sha with upstream tag comment", forkSHA, "v4.2.2", checkFail},
		{"wrong tag label", otherSHA, "v4.2.2", checkFail},
		{"unknown tag", upstreamSHA, "v9.9.9", checkFail},
		{"no comment", upstreamSHA, "", checkSkip},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d.pinnedSHA, d.pinnedTag = tt.sha, tt.tag
			if got := checkPinComment(d, ""); got.outcome != tt.want {
				t.Errorf("outcome = %v (%s), want %v", got.outcome, got.detail, tt.want)
			}
		})
	}
}

func TestCheckUpstreamPin(t *testing.T) {
	fakeGitHub(t, upstreamAPI)
	repo := map[string]interface{}{"default_branch": "main"}

	tests := []struct {
		name string
		sha  string
		tag  string
		want checkOutcome
	}{
		{"genuine pin with tag", upstreamSHA, "v4.2.2", checkPass},
		{"genuine pin, no tag, on default branch", upstreamSHA, "", checkPass},
		{"fork-only sha claiming upstream tag", forkSHA, "v4.2.2", checkFail},
		{"fork-only sha, no tag", forkSHA, "", checkFail},
		{"diverged from default branch", otherSHA, "", checkFail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := dep{owner: "actions", repo: "checkout", pinnedSHA: tt.sha, pinnedTag: tt.tag}
			if got := checkUpstreamPin(d, repo, ""); got.outcome != tt.want {
				t.Errorf("outcome = %v (%s), want %v", got.outcome, got.detail, tt.want)
			}
		})
	}

	if got := checkUpstreamPin(dep{owner: "a", repo: "b"}, repo, ""); got.outcome != checkSkip {
		t.Errorf("no pin: outcome = %v, want skip", got.outcome)
	}
}

func TestRunChecks_ForkPinSkipsSignedPin(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/actions/checkout" {
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
			return
		}
		upstreamAPI(w, r)
	})
	d := dep{source: SourceGHA, owner: "actions", repo: "checkout", pinnedSHA: forkSHA, pinnedTag: "v4.2.2"}
	checks := runChecks(d, nil, refScan{}, "")

	byName := map[string]checkResult{}
	for _, c := range checks {
		byName[c.name] = c
	}
	if byName["upstream-pin"].outcome != checkFail || byName["pin-comment"].outcome != checkFail {
		t.Fatalf("expected upstream-pin and pin-comment to fail, got %+v", checks)
	}
	if byName["signed-pin"].outcome != checkSkip {
		t.Errorf("signed-pin must not count for a non-upstream pin, got %+v", byName["signed-pin"])
	}
	if got := bucket(checks); got != "RISK" {
		t.Errorf("bucket = %s, want RISK", got)
	}
}

func TestPinTagFromLine(t *testing.T) {
	tests := map[string]string{
		"      - uses: actions/checkout@" + upstreamSHA + " # v4.2.2": "v4.2.2",
		"      - uses: actions/checkout@" + upstreamSHA + "  #v4.2.2": "v4.2.2",
		"      - uses: actions/checkout@" + upstreamSHA:               "",
		"      - uses: actions/checkout@v4":                           "",
	}
	for line, want := range tests {
		if got := pinTagFromLine(line); got != want {
			t.Errorf("pinTagFromLine(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestAnalyzeWorkflow_ShortSHAAndMissingComment(t *testing.T) {
	content := []byte("on: [push]\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n" +
		"      - uses: actions/checkout@a1b2c3d\n" +
		"      - uses: actions/setup-go@" + upstreamSHA + "\n" +
		"      - uses: actions/cache@" + upstreamSHA + " # v4.2.2\n" +
		"      - uses: actions/upload-artifact@v4\n")
	a := AnalyzeWorkflow("w.yml", content)

	got := map[string]StepAnalysis{}
	for _, s := range a.Steps {
		got[s.Action] = s
	}
	if s := got["actions/checkout"]; !s.IsShortSHA || s.IsSHAPinned {
		t.Errorf("short SHA: IsShortSHA=%v IsSHAPinned=%v, want true/false", s.IsShortSHA, s.IsSHAPinned)
	}
	if s := got["actions/setup-go"]; !s.MissingTagComment || !s.IsSHAPinned {
		t.Errorf("bare SHA: MissingTagComment=%v IsSHAPinned=%v, want true/true", s.MissingTagComment, s.IsSHAPinned)
	}
	if s := got["actions/cache"]; s.MissingTagComment || s.IsShortSHA {
		t.Errorf("sha # tag should flag nothing, got %+v", s)
	}
	if s := got["actions/upload-artifact"]; s.IsShortSHA || s.MissingTagComment {
		t.Errorf("floating tag should flag nothing, got %+v", s)
	}
}

func TestPreCommitPinTags(t *testing.T) {
	data := []byte("repos:\n  - repo: https://github.com/a/b\n    rev: " + upstreamSHA + " # v1.2.3\n" +
		"  - repo: https://github.com/c/d\n    rev: " + forkSHA + "  # frozen: v2.0.0\n" +
		"  - repo: https://github.com/e/f\n    rev: " + otherSHA + "\n")
	got := preCommitPinTags(data)
	if got[upstreamSHA] != "v1.2.3" || got[forkSHA] != "v2.0.0" || got[otherSHA] != "" {
		t.Errorf("preCommitPinTags = %v", got)
	}
}

func TestVerifyPin(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/actions/checkout" {
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
			return
		}
		upstreamAPI(w, r)
	})
	base := dep{owner: "actions", repo: "checkout"}

	tests := []struct {
		name     string
		sha, tag string
		want     checkOutcome
	}{
		{"genuine pin with tag", upstreamSHA, "v4.2.2", checkPass},
		{"genuine bare pin on default branch", upstreamSHA, "", checkPass},
		{"fork-only sha", forkSHA, "v4.2.2", checkFail},
		{"fork-only bare sha", forkSHA, "", checkFail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := base
			d.pinnedSHA, d.pinnedTag = tt.sha, tt.tag
			if got := verifyPin(d, ""); got.outcome != tt.want {
				t.Errorf("outcome = %v (%s), want %v", got.outcome, got.detail, tt.want)
			}
		})
	}
}

func TestExistingPinSHA(t *testing.T) {
	if got := existingPinSHA([]string{"a/b", upstreamSHA + " # v1"}, upstreamSHA); got != upstreamSHA {
		t.Errorf("sha # tag: got %q", got)
	}
	if got := existingPinSHA([]string{"a/b", forkSHA}, ""); got != forkSHA {
		t.Errorf("bare sha: got %q", got)
	}
	if got := existingPinSHA([]string{"a/b", "v4"}, ""); got != "" {
		t.Errorf("tag ref: got %q, want empty", got)
	}
	if got := existingPinSHA([]string{"a/b"}, ""); got != "" {
		t.Errorf("no ref: got %q, want empty", got)
	}
}

// A workflow pinned to a fork-only SHA must be left exactly as it was.
func TestUpdateGHA_RefusesForkPin(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/actions/checkout":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
			return
		case "/repos/actions/checkout/releases/latest":
			// Without the refusal, swot would happily repin to this.
			_, _ = w.Write([]byte(`{"tag_name":"v4.2.2"}`))
			return
		}
		upstreamAPI(w, r)
	})

	for name, ref := range map[string]string{
		"with tag comment": forkSHA + " # v4.2.2",
		"bare sha":         forkSHA,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "ci.yml")
			content := "on: [push]\npermissions:\n  contents: read\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@" + ref + "\n"
			if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			days := uint(0)
			f := &Flags{File: file, Directory: dir, Days: &days, Entries: []string{file}, Update: true, ContinueOnError: true}
			if err := f.UpdateGHA(file); err != nil {
				t.Fatalf("UpdateGHA: %v", err)
			}
			got, _ := os.ReadFile(file)
			if string(got) != content {
				t.Errorf("fork pin was rewritten:\n%s", got)
			}
		})
	}
}
