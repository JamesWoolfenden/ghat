package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	vhRepo = "https://charts.example.com"
	vhNew  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// vhLock writes a lock recording the given charts at 1.0.0 with lockHex and
// returns its root.
func vhLock(t *testing.T, charts ...string) string {
	t.Helper()
	root := t.TempDir()
	l := &HelmLock{}
	for _, c := range charts {
		l.Set(HelmLockEntry{Repository: vhRepo, Chart: c, Version: "1.0.0", Digest: "sha256:" + lockHex})
	}
	data, err := l.Render()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, filepath.FromSlash(HelmLockFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// vhHelmfile has a recorded chart "app" and an unrecorded sibling "other".
func vhHelmfile() []byte {
	return []byte("repositories:\n  - name: repo\n    url: " + vhRepo + "\nreleases:\n  - name: app\n    chart: repo/app\n    version: 1.0.0\n  - name: other\n    chart: repo/other\n    version: 1.0.0\n")
}

func TestVerifyHelm_Moved(t *testing.T) {
	root := vhLock(t, "app")
	s := &indexStub{digest: "sha256:" + vhNew}
	stubHelmIndex(t, s)
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 1 {
		t.Fatalf("want 1 finding, got %+v", got)
	}
	f := got[0]
	if f.Kind != KindHelm || f.Check != CheckMovedTag || f.Severity != SeverityError {
		t.Errorf("bad finding %+v", f)
	}
	if f.PinnedSHA != "sha256:"+lockHex || f.ResolvedSHA != "sha256:"+vhNew {
		t.Errorf("digests wrong: %+v", f)
	}
	if f.Ref != vhRepo+"/app@1.0.0" || f.Line == 0 {
		t.Errorf("ref/line wrong: %+v", f)
	}
}

func TestVerifyHelm_Matches(t *testing.T) {
	root := vhLock(t, "app")
	s := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s)
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 0 {
		t.Fatalf("want none, got %+v", got)
	}
	if s.calls == 0 {
		t.Fatal("positive control: index was never fetched, test is vacuous")
	}
}

func TestVerifyHelm_UnrecordedIsSilent(t *testing.T) {
	root := vhLock(t, "app") // "other" is unrecorded
	s := &indexStub{digest: "sha256:" + vhNew}
	stubHelmIndex(t, s)
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 1 || !strings.Contains(got[0].Ref, "/app@") {
		t.Fatalf("want only the recorded chart's finding, got %+v", got)
	}
}

func TestVerifyHelm_LookupFailedIsNote(t *testing.T) {
	root := vhLock(t, "app")
	stubHelmIndex(t, &indexStub{err: errors.New("boom")})
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 1 || got[0].Check != CheckLookupFailed || got[0].Severity != SeverityNote || got[0].Kind != KindHelm {
		t.Fatalf("want one lookup-failed note, got %+v", got)
	}
}

func TestVerifyHelm_VersionMissingIsNote(t *testing.T) {
	root := vhLock(t, "app")
	orig := helmIndexFetch
	helmIndexFetch = func(string) (*helmIndex, error) { return &helmIndex{Entries: map[string][]helmIndexEntry{}}, nil }
	t.Cleanup(func() { helmIndexFetch = orig })
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 1 || got[0].Check != CheckLookupFailed || got[0].Severity != SeverityNote {
		t.Fatalf("want one lookup-failed note, got %+v", got)
	}
}

func TestVerifyHelm_OfflineMakesNoRequest(t *testing.T) {
	noNetwork(t)
	root := vhLock(t, "app")
	orig := helmIndexFetch
	helmIndexFetch = func(string) (*helmIndex, error) {
		t.Error("offline verify fetched a helm index")
		return nil, errors.New("no")
	}
	t.Cleanup(func() { helmIndexFetch = orig })
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{HelmLockRoot: root})
	if len(got) != 0 {
		t.Fatalf("want none offline, got %+v", got)
	}
	// Positive control: the same input does fetch when online.
	fetched := false
	helmIndexFetch = func(string) (*helmIndex, error) { fetched = true; return nil, errors.New("no") }
	VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if !fetched {
		t.Fatal("positive control: online run did not fetch")
	}
}

func TestVerifyHelm_EmptyRootDisables(t *testing.T) {
	root := vhLock(t, "app")
	s := &indexStub{digest: "sha256:" + vhNew}
	stubHelmIndex(t, s)
	if got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true}); len(got) != 0 || s.calls != 0 {
		t.Fatalf("empty HelmLockRoot must disable: %+v calls=%d", got, s.calls)
	}
	if got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root}); len(got) != 1 {
		t.Fatalf("positive control failed: %+v", got)
	}
}

func TestVerifyHelm_SharedLookups(t *testing.T) {
	root := vhLock(t, "app")
	s := &indexStub{digest: "sha256:" + vhNew}
	stubHelmIndex(t, s)
	v := NewVerifier(VerifyOptions{Online: true, HelmLockRoot: root})
	a := v.Verify(filepath.Join(root, "a", "helmfile.yaml"), vhHelmfile())
	b := v.Verify(filepath.Join(root, "b", "helmfile.yaml"), vhHelmfile())
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("want a finding per file, got %+v / %+v", a, b)
	}
	if s.calls != 1 {
		t.Fatalf("want 1 fetch for shared repo, got %d", s.calls)
	}
}

func TestVerifyHelm_CorruptLockWarnsOnce(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, filepath.FromSlash(HelmLockFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("entries: [unclosed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &indexStub{digest: "sha256:" + vhNew}
	stubHelmIndex(t, s)
	v := NewVerifier(VerifyOptions{Online: true, HelmLockRoot: root})
	a := v.Verify(filepath.Join(root, "a", "helmfile.yaml"), vhHelmfile())
	b := v.Verify(filepath.Join(root, "b", "helmfile.yaml"), vhHelmfile())
	if len(a) != 1 || a[0].Check != CheckLookupFailed || a[0].Severity != SeverityWarning ||
		!strings.HasPrefix(a[0].Detail, "helm lock unreadable: ") {
		t.Fatalf("want one unreadable warning, got %+v", a)
	}
	if len(b) != 0 {
		t.Fatalf("warning must be reported once per run, got %+v", b)
	}
	if s.calls != 0 {
		t.Fatalf("no comparisons with an unreadable lock, got %d fetches", s.calls)
	}
}

func TestCheckPins_HelmEndToEnd(t *testing.T) {
	root := vhLock(t, "app")
	if err := os.WriteFile(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), 0o644); err != nil {
		t.Fatal(err)
	}
	stubHelmIndex(t, &indexStub{digest: "sha256:" + vhNew})
	wd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	f := &Flags{Directory: root}
	got, err := f.CheckPins(VerifyOptions{Online: true})
	if err != nil {
		t.Fatal(err)
	}
	var moved []PinFinding
	for _, g := range got {
		if g.Kind == KindHelm && g.Check == CheckMovedTag {
			moved = append(moved, g)
		}
	}
	if len(moved) != 1 || moved[0].File != "helmfile.yaml" {
		t.Fatalf("want one moved helm finding in helmfile.yaml, got %+v", got)
	}
}

func TestVerifyHelm_OneFetchPerRepository(t *testing.T) {
	root := vhLock(t, "app", "other")
	s := &indexStub{digest: "sha256:" + vhNew}
	stubHelmIndex(t, s)
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 2 {
		t.Fatalf("want a finding per recorded chart, got %+v", got)
	}
	if s.calls != 1 {
		t.Fatalf("want 1 fetch for one repository, got %d", s.calls)
	}
}

func TestVerifyHelm_FetchErrorMemoisedPerRepository(t *testing.T) {
	root := vhLock(t, "app", "other")
	s := &indexStub{err: errors.New("boom")}
	stubHelmIndex(t, s)
	got := VerifyPins(filepath.Join(root, "helmfile.yaml"), vhHelmfile(), VerifyOptions{Online: true, HelmLockRoot: root})
	if len(got) != 2 || got[0].Check != CheckLookupFailed || got[1].Check != CheckLookupFailed {
		t.Fatalf("want a note per chart, got %+v", got)
	}
	if s.calls != 1 {
		t.Fatalf("want 1 fetch (failure memoised), got %d", s.calls)
	}
}
