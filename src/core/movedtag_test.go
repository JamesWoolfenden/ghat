package core

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateDockerfile_MovedTagKeepsPin(t *testing.T) {
	stubImageDigests(t, "sha256:bbbb")
	path := writeTempDockerfile(t, "FROM golang:1.22@sha256:aaaa\n")

	f := &Flags{}
	if err := f.UpdateDockerfile(path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "FROM golang:1.22@sha256:aaaa\n" {
		t.Errorf("moved tag was rewritten: %q", got)
	}
	var moved *MovedTagsError
	if err := f.movedTagsErr(); !errors.As(err, &moved) || len(moved.Refs) != 1 {
		t.Fatalf("want one moved tag recorded, got %v", err)
	}
}

func TestUpdateDockerfile_MovedTagAccepted(t *testing.T) {
	stubImageDigests(t, "sha256:bbbb")
	path := writeTempDockerfile(t, "FROM golang:1.22@sha256:aaaa\n")

	f := &Flags{AcceptMovedTags: true}
	if err := f.UpdateDockerfile(path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "FROM golang:1.22@sha256:bbbb\n" {
		t.Errorf("accepted moved tag not written: %q", got)
	}
	if err := f.movedTagsErr(); err != nil {
		t.Errorf("no error expected with --accept-moved-tags, got %v", err)
	}
}

func TestAction_MovedTagFailsRun(t *testing.T) {
	stubImageDigests(t, "sha256:bbbb")
	path := writeTempDockerfile(t, "FROM golang:1.22@sha256:aaaa\n")

	f := &Flags{File: path}
	err := f.Action(ActionDock)
	var moved *MovedTagsError
	if !errors.As(err, &moved) {
		t.Fatalf("want MovedTagsError from Action, got %v", err)
	}
	if !onlyMovedTags(err) {
		t.Errorf("onlyMovedTags = false for a run whose only failure is a moved tag: %v", err)
	}
}

func TestOnlyMovedTags(t *testing.T) {
	moved := &MovedTagsError{Refs: []string{"a"}}
	other := errors.New("boom")
	cases := []struct {
		err  error
		want bool
	}{
		{nil, true},
		{moved, true},
		{&executeActionError{action: "x", err: errors.Join(nil, moved)}, true},
		{errors.Join(fmt.Errorf("swot: %w", other), moved), false},
		{other, false},
	}
	for i, c := range cases {
		if got := onlyMovedTags(c.err); got != c.want {
			t.Errorf("case %d: onlyMovedTags(%v) = %v, want %v", i, c.err, got, c.want)
		}
	}
}

// movedTagAPI serves actions/checkout whose latest release v4.2.2 now resolves to
// upstreamSHA, while the workflow pins otherSHA (an older commit on main) to v4.2.2.
func movedTagAPI(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/repos/actions/checkout":
		_, _ = w.Write([]byte(`{"default_branch":"main"}`))
	case strings.HasSuffix(r.URL.Path, "/releases/latest"):
		_, _ = w.Write([]byte(`{"tag_name":"v4.2.2"}`))
	case strings.Contains(r.URL.Path, "/compare/main..."+otherSHA):
		_, _ = w.Write([]byte(`{"status":"behind"}`))
	default:
		upstreamAPI(w, r)
	}
}

func writeTempWorkflow(t *testing.T, content string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".github", "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ci.yml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const movedWorkflow = "permissions: {}\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@" + otherSHA + " # v4.2.2\n"

func TestUpdateGHA_MovedTagKeepsPin(t *testing.T) {
	fakeGitHub(t, movedTagAPI)
	path := writeTempWorkflow(t, movedWorkflow)
	days := uint(0)

	f := &Flags{Days: &days}
	if err := f.UpdateGHA(path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), otherSHA) || strings.Contains(string(got), upstreamSHA) {
		t.Errorf("moved action tag was rewritten:\n%s", got)
	}
	if f.movedTagsErr() == nil {
		t.Error("want moved tag recorded")
	}

	f = &Flags{Days: &days, AcceptMovedTags: true}
	if err := f.UpdateGHA(path); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(path)
	if !strings.Contains(string(got), upstreamSHA+" # v4.2.2") {
		t.Errorf("--accept-moved-tags did not write the new pin:\n%s", got)
	}
}
