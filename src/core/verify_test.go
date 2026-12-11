package core

import (
	"net/http"
	"strings"
	"testing"
)

func checksOf(fs []PinFinding) map[string]PinFinding {
	m := map[string]PinFinding{}
	for _, f := range fs {
		m[f.Ref+"|"+f.Check] = f
	}
	return m
}

func noNetwork(t *testing.T) {
	t.Helper()
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("offline verify made a request: %s", r.URL)
		http.NotFound(w, r)
	})
}

const staticWorkflow = `jobs:
  b:
    runs-on: ubuntu-latest
    container: node:20
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go
      - uses: actions/cache@abc1234
      - uses: actions/upload-artifact@` + upstreamSHA + `
      - uses: actions/setup-node@v4 # ghat:suppress vendored
      - uses: ./local-action
      - uses: actions/download-artifact@` + upstreamSHA + ` # v4.1.0
`

func TestVerifyPins_WorkflowStatic(t *testing.T) {
	noNetwork(t)
	got := checksOf(VerifyPins(".github/workflows/ci.yml", []byte(staticWorkflow), VerifyOptions{}))

	want := map[string]string{
		"actions/checkout|" + CheckUnpinned:            SeverityError,
		"actions/setup-go|" + CheckUnpinned:            SeverityError,
		"actions/cache|" + CheckShortSHA:               SeverityError,
		"actions/upload-artifact|" + CheckNoTagComment: SeverityWarning,
		"node:20|" + CheckUnpinned:                     SeverityError,
	}
	for k, sev := range want {
		f, ok := got[k]
		if !ok {
			t.Errorf("missing finding %s", k)
			continue
		}
		if f.Severity != sev {
			t.Errorf("%s severity = %s, want %s", k, f.Severity, sev)
		}
		if f.Line == 0 {
			t.Errorf("%s has no line", k)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d findings, want %d: %v", len(got), len(want), got)
	}
}

func TestVerifyPins_WorkflowMovedTag(t *testing.T) {
	fakeGitHub(t, movedTagAPI)
	wf := "jobs:\n  b:\n    steps:\n      - uses: actions/checkout@" + otherSHA + " # v4.2.2\n"
	fs := VerifyPins(".github/workflows/ci.yml", []byte(wf), VerifyOptions{Online: true})
	got := checksOf(fs)

	f, ok := got["actions/checkout|"+CheckMovedTag]
	if !ok {
		t.Fatalf("want moved-tag, got %v", fs)
	}
	if f.ResolvedSHA != upstreamSHA || f.PinnedSHA != otherSHA || f.Line != 4 {
		t.Errorf("moved-tag finding = %+v", f)
	}
	// otherSHA is behind main in movedTagAPI, so it is a genuine upstream commit.
	if _, bad := got["actions/checkout|"+CheckNotUpstream]; bad {
		t.Errorf("upstream commit reported as not-upstream: %v", fs)
	}
}

func TestVerifyPins_WorkflowOnlineChecks(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/actions/checkout" {
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
			return
		}
		upstreamAPI(w, r)
	})
	cases := []struct {
		ref, check string
	}{
		{upstreamSHA + " # v4.2.2", ""},           // genuine
		{forkSHA + " # v4.2.2", CheckNotUpstream}, // imposter commit claiming the tag
		{upstreamSHA + " # v9.9.9", CheckTagMissing},
	}
	for _, c := range cases {
		wf := "jobs:\n  b:\n    steps:\n      - uses: actions/checkout@" + c.ref + "\n"
		got := checksOf(VerifyPins(".github/workflows/ci.yml", []byte(wf), VerifyOptions{Online: true}))
		if c.check == "" {
			for k, f := range got {
				if f.Severity == SeverityError {
					t.Errorf("%s: unexpected %s", c.ref, k)
				}
			}
			continue
		}
		if _, ok := got["actions/checkout|"+c.check]; !ok {
			t.Errorf("%s: want %s, got %v", c.ref, c.check, got)
		}
	}
}

func TestVerifyPins_PreCommit(t *testing.T) {
	noNetwork(t)
	cfg := `repos:
  - repo: https://github.com/pre-commit/pre-commit-hooks
    rev: v4.5.0
    hooks: [{id: trailing-whitespace}]
  - repo: https://github.com/a/b
    rev: ` + upstreamSHA + ` # frozen: v1.0.0
  - repo: https://github.com/c/d
    rev: ` + otherSHA + `
  - repo: local
    hooks: [{id: x}]
`
	got := checksOf(VerifyPins(".pre-commit-config.yaml", []byte(cfg), VerifyOptions{}))
	if f, ok := got["https://github.com/pre-commit/pre-commit-hooks|"+CheckUnpinned]; !ok || f.Line != 3 {
		t.Errorf("want unpinned hook at line 3, got %v", got)
	}
	if _, ok := got["https://github.com/c/d|"+CheckNoTagComment]; !ok {
		t.Errorf("want no-tag-comment for bare SHA rev, got %v", got)
	}
	if len(got) != 2 {
		t.Errorf("got %d findings, want 2: %v", len(got), got)
	}
}

func TestVerifyPins_DockerfileMovedDigest(t *testing.T) {
	stubImageDigests(t, "sha256:bbbb")
	df := "FROM golang:1.22@sha256:aaaa AS build\nFROM alpine:3.20\nFROM scratch\nCOPY --from=build /a /a\n"

	offline := checksOf(VerifyPins("Dockerfile", []byte(df), VerifyOptions{}))
	if _, ok := offline["alpine:3.20|"+CheckUnpinned]; !ok || len(offline) != 1 {
		t.Errorf("offline: want only alpine unpinned, got %v", offline)
	}

	online := checksOf(VerifyPins("Dockerfile", []byte(df), VerifyOptions{Online: true}))
	f, ok := online["golang:1.22@sha256:aaaa|"+CheckMovedTag]
	if !ok || f.ResolvedSHA != "sha256:bbbb" || f.Line != 1 {
		t.Errorf("online: want moved-tag on golang, got %v", online)
	}
}

func TestVerifyPins_KubeCommentTag(t *testing.T) {
	stubImageDigests(t, "sha256:aaaa")
	k := `apiVersion: apps/v1
kind: Deployment
spec:
  template:
    spec:
      containers:
        - image: nginx@sha256:aaaa # 1.27
        - image: redis@sha256:cccc
        - image: busybox:1.36
`
	got := checksOf(VerifyPins("deploy.yaml", []byte(k), VerifyOptions{Online: true}))
	if _, ok := got["busybox:1.36|"+CheckUnpinned]; !ok {
		t.Errorf("want busybox unpinned, got %v", got)
	}
	if _, ok := got["redis@sha256:cccc|"+CheckNoTagComment]; !ok {
		t.Errorf("want note for tagless digest, got %v", got)
	}
	if _, ok := got["nginx@sha256:aaaa # 1.27|"+CheckMovedTag]; ok {
		t.Errorf("matching digest reported as moved: %v", got)
	}
	for k, f := range got {
		if f.Check == CheckMovedTag {
			t.Errorf("unexpected moved tag %s", k)
		}
	}
}

func TestVerifyPins_Terraform(t *testing.T) {
	noNetwork(t)
	tf := `module "a" {
  source  = "JamesWoolfenden/ip/http"
  version = "0.3.12"
}
module "b" {
  source = "git::https://github.com/x/y.git?ref=v1.0.0"
}
module "c" {
  source = "git::https://github.com/x/y.git?ref=` + upstreamSHA + `"
}
module "d" {
  source = "./local"
}
`
	got := checksOf(VerifyPins("main.tf", []byte(tf), VerifyOptions{}))
	if f, ok := got["JamesWoolfenden/ip/http|"+CheckUnpinned]; !ok || f.Line != 2 || f.Tag != "0.3.12" {
		t.Errorf("want registry module unpinned at line 2, got %v", got)
	}
	if _, ok := got["git::https://github.com/x/y.git?ref=v1.0.0|"+CheckUnpinned]; !ok {
		t.Errorf("want git tag ref unpinned, got %v", got)
	}
	if len(got) != 2 {
		t.Errorf("got %d findings, want 2: %v", len(got), got)
	}
}

func TestVerifyPins_UnknownFile(t *testing.T) {
	if fs := VerifyPins("README.md", []byte("uses: a/b@v1"), VerifyOptions{Online: true}); len(fs) != 0 {
		t.Errorf("want no findings for README, got %v", fs)
	}
}

// annotatedTagAPI serves a.b/hook where v1.0.0 is an annotated tag: the ref
// points at tag object tagObjSHA, which points at commit upstreamSHA.
const tagObjSHA = "44444444444444444444444444444444444444dd"

func annotatedTagAPI(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/git/ref/tags/v1.0.0"), strings.HasSuffix(r.URL.Path, "/git/refs/tags/v1.0.0"):
		_, _ = w.Write([]byte(`{"object":{"type":"tag","sha":"` + tagObjSHA + `","url":"https://api.github.com/repos/a/hook/git/tags/` + tagObjSHA + `"}}`))
	case strings.HasSuffix(r.URL.Path, "/git/tags/"+tagObjSHA):
		_, _ = w.Write([]byte(`{"object":{"type":"commit","sha":"` + upstreamSHA + `"}}`))
	default:
		http.NotFound(w, r)
	}
}

func TestVerifyPins_AnnotatedTagObjectPinIsNotMoved(t *testing.T) {
	fakeGitHub(t, annotatedTagAPI)
	for _, pin := range []string{tagObjSHA, upstreamSHA} {
		cfg := "repos:\n  - repo: https://github.com/a/hook\n    rev: " + pin + " # frozen: v1.0.0\n"
		for _, f := range VerifyPins(".pre-commit-config.yaml", []byte(cfg), VerifyOptions{Online: true}) {
			if f.Severity == SeverityError {
				t.Errorf("pin %s: unexpected %s: %s", pin[:8], f.Check, f.Detail)
			}
		}
	}
	cfg := "repos:\n  - repo: https://github.com/a/hook\n    rev: " + otherSHA + " # frozen: v1.0.0\n"
	if got := checksOf(VerifyPins(".pre-commit-config.yaml", []byte(cfg), VerifyOptions{Online: true})); len(got) == 0 {
		t.Error("a pin that matches neither the commit nor the tag object must be reported")
	}
}
