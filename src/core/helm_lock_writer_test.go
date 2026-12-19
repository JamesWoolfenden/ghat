package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

const lockHex = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type indexStub struct {
	calls   int
	digest  string
	created string
	err     error
	repos   []string
}

func stubHelmIndex(t *testing.T, s *indexStub) {
	t.Helper()
	orig := helmIndexFetch
	helmIndexFetch = func(repository string) (*helmIndex, error) {
		s.calls++
		s.repos = append(s.repos, repository)
		if s.err != nil {
			return nil, s.err
		}
		entries := map[string][]helmIndexEntry{}
		for _, c := range []string{"app", "other", "third"} {
			entries[c] = []helmIndexEntry{{Version: "1.0.0", Digest: s.digest, Created: s.created}}
		}
		return &helmIndex{Entries: entries}, nil
	}
	t.Cleanup(func() { helmIndexFetch = orig })
}

func helmfileFor(repo, chart, version string) string {
	return "repositories:\n  - name: repo\n    url: " + repo + "\nreleases:\n  - name: app\n    chart: repo/" + chart + "\n    version: " + version + "\n"
}

func newLockDir(t *testing.T, files map[string]string) (*Flags, string) {
	t.Helper()
	dir := t.TempDir()
	var entries []string
	for n, c := range files {
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, p)
	}
	return &Flags{Directory: dir, Entries: entries}, filepath.Join(dir, ".ghat", "helm.lock.yml")
}

func TestRecordHelmLock_NewEntry(t *testing.T) {
	stubHelmIndex(t, &indexStub{digest: "sha256:" + lockHex})
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	want := "# Managed by ghat. Pins classic Helm repository charts by digest.\ncharts:\n    - repository: https://charts.example.com\n      chart: app\n      version: 1.0.0\n      digest: sha256:" + lockHex + "\n"
	if got := readFile(t, lock); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRecordHelmLock_AllSources(t *testing.T) {
	stubHelmIndex(t, &indexStub{digest: "sha256:" + lockHex})
	f, lock := newLockDir(t, map[string]string{
		"Chart.yaml":    "apiVersion: v2\nname: x\nversion: 0.1.0\ndependencies:\n  - name: app\n    repository: https://a.example.com\n    version: 1.0.0\n",
		"helmfile.yaml": helmfileFor("https://b.example.com", "app", "1.0.0"),
		"argocd.yaml":   "apiVersion: argoproj.io/v1alpha1\nkind: Application\nspec:\n  source:\n    repoURL: https://c.example.com\n    chart: app\n    targetRevision: 1.0.0\n",
		"main.tf":       "resource \"helm_release\" \"x\" {\n  repository = \"https://d.example.com\"\n  chart      = \"app\"\n  version    = \"1.0.0\"\n}\n",
	})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, lock)
	for _, h := range []string{"a", "b", "c", "d"} {
		if n := strings.Count(got, "repository: https://"+h+".example.com\n"); n != 1 {
			t.Errorf("repo %s recorded %d times:\n%s", h, n, got)
		}
	}
}

func TestRecordHelmLock_RerunIsNoOp(t *testing.T) {
	stubHelmIndex(t, &indexStub{digest: "sha256:" + lockHex})
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	first := readFile(t, lock)
	fi, _ := os.Stat(lock)
	time.Sleep(20 * time.Millisecond)

	f2 := &Flags{Directory: f.Directory, Entries: f.Entries, Report: &Report{}}
	if err := f2.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	fi2, _ := os.Stat(lock)
	if readFile(t, lock) != first || !fi2.ModTime().Equal(fi.ModTime()) {
		t.Error("lock was rewritten")
	}
	if len(f2.Report.Changes) != 0 {
		t.Errorf("unexpected report changes: %v", f2.Report.Changes)
	}
}

func TestRecordHelmLock_MovedKept(t *testing.T) {
	s := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s)
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	first := readFile(t, lock)

	s.digest = helmDigestB
	f2 := &Flags{Directory: f.Directory, Entries: f.Entries}
	if err := f2.Action(ActionKube); err == nil {
		t.Fatal("want moved tag error")
	} else {
		var moved *MovedTagsError
		if !errors.As(err, &moved) {
			t.Fatalf("want *MovedTagsError, got %v", err)
		}
	}
	if len(f2.movedTags) != 1 {
		t.Errorf("movedTags = %v", f2.movedTags)
	}
	if readFile(t, lock) != first {
		t.Error("lock changed despite moved tag")
	}
}

func TestRecordHelmLock_MovedAccepted(t *testing.T) {
	s := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s)
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	s.digest = helmDigestB
	f2 := &Flags{Directory: f.Directory, Entries: f.Entries, AcceptMovedTags: true}
	if err := f2.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, lock)
	if !strings.Contains(got, helmDigestB) || strings.Contains(got, lockHex) {
		t.Errorf("new digest not written:\n%s", got)
	}
}

func TestRecordHelmLock_DryRun(t *testing.T) {
	stubHelmIndex(t, &indexStub{digest: "sha256:" + lockHex})
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	f.DryRun = true
	f.Report = &Report{}
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("lock written in dry run")
	}
	if len(f.Report.Changes) == 0 {
		t.Error("diff not reported")
	}
}

func TestRecordHelmLock_FetchFailureSkips(t *testing.T) {
	stubHelmIndex(t, &indexStub{err: errors.New("boom")})
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	if err := f.Action(ActionKube); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("lock written after fetch failure")
	}
}

func TestRecordHelmLock_StableCooldown(t *testing.T) {
	days := uint(7)
	s := &indexStub{digest: "sha256:" + lockHex, created: time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)}
	stubHelmIndex(t, s)
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	f.Stable = &days
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("too-new chart recorded")
	}

	var buf strings.Builder
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	s.created = ""
	f2 := &Flags{Directory: f.Directory, Entries: f.Entries, Stable: &days}
	if err := f2.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, lock), lockHex) {
		t.Error("zero-created chart not recorded")
	}
	if !strings.Contains(buf.String(), "--stable could not be applied") {
		t.Errorf("no warning: %s", buf.String())
	}
}

func TestRecordHelmLock_SkipsIneligible(t *testing.T) {
	s := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s)
	f, lock := newLockDir(t, map[string]string{
		"a/helmfile.yaml": helmfileFor("http://charts.example.com", "app", "1.0.0"),
		"b/helmfile.yaml": "releases:\n  - name: a\n    chart: oci://registry.example.com/charts/app\n    version: 1.0.0\n",
		"c/helmfile.yaml": helmfileFor("https://charts.example.com", "app", "^1.0.0"),
		"d/helmfile.yaml": helmfileFor("https://charts.example.com", "app", `""`),
		"e/helmfile.yaml": strings.Replace(helmfileFor("https://charts.example.com", "app", "1.0.0"), "version: 1.0.0", "version: 1.0.0 # ghat:suppress", 1),
		"f/helmfile.yaml": helmfileFor("https://user:secret@charts.example.com", "app", "1.0.0"),
	})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if s.calls != 0 {
		t.Errorf("fetch called %d times for %v", s.calls, s.repos)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("lock written")
	}
}

func TestRecordHelmLock_OneFetchPerRepo(t *testing.T) {
	s := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s)
	f, lock := newLockDir(t, map[string]string{"helmfile.yaml": "repositories:\n  - name: repo\n    url: https://charts.example.com\nreleases:\n" +
		"  - name: a\n    chart: repo/app\n    version: 1.0.0\n  - name: b\n    chart: repo/other\n    version: 1.0.0\n  - name: c\n    chart: repo/third\n    version: 1.0.0\n"})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 {
		t.Errorf("fetch calls = %d", s.calls)
	}
	if n := strings.Count(readFile(t, lock), "digest:"); n != 3 {
		t.Errorf("entries = %d", n)
	}
}

func TestAction_KubeSingleFileRecordsLock(t *testing.T) {
	stubHelmIndex(t, &indexStub{digest: "sha256:" + lockHex})
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile("helmfile.yaml", []byte(helmfileFor("https://charts.example.com", "app", "1.0.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&Flags{File: "helmfile.yaml"}).Action(ActionKube); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, filepath.Join(dir, ".ghat", "helm.lock.yml")), lockHex) {
		t.Error("lock not recorded")
	}
}

func captureLog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	return &buf
}

func writeLockFile(t *testing.T, dir, content string) string {
	t.Helper()
	p := filepath.Join(dir, ".ghat", "helm.lock.yml")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRecordHelmLock_FlushesDespiteLaterFileFailure(t *testing.T) {
	f, lock := newLockDir(t, map[string]string{
		"a/helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0"),
		"b/helmfile.yaml": helmfileFor("https://other.example.com", "other", "1.0.0"),
	})
	a, b := filepath.Join(f.Directory, "a/helmfile.yaml"), filepath.Join(f.Directory, "b/helmfile.yaml")
	f.Entries = []string{a, b}
	orig := helmIndexFetch
	helmIndexFetch = func(repository string) (*helmIndex, error) {
		_ = os.Remove(b) // b vanishes after discovery, so UpdateHelm(b) fails
		return &helmIndex{Entries: map[string][]helmIndexEntry{"app": {{Version: "1.0.0", Digest: "sha256:" + lockHex}}}}, nil
	}
	t.Cleanup(func() { helmIndexFetch = orig })

	if err := f.UpdateHelms(); err == nil {
		t.Fatal("want error from the vanished file")
	}
	if !strings.Contains(readFile(t, lock), "chart: app") {
		t.Error("first file's digest not recorded")
	}

	// Same with ContinueOnError: skipped file, lock still written.
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(helmfileFor("https://other.example.com", "other", "1.0.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	f2 := &Flags{Directory: f.Directory, Entries: f.Entries, ContinueOnError: true}
	if err := f2.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, lock), "chart: app") {
		t.Error("lock not written with ContinueOnError")
	}
}

func TestRecordHelmLock_CorruptLockErrorsOnce(t *testing.T) {
	s := &indexStub{digest: "sha256:" + lockHex}
	stubHelmIndex(t, s)
	f, _ := newLockDir(t, map[string]string{
		"a/helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0"),
		"b/helmfile.yaml": helmfileFor("https://charts.example.com", "other", "1.0.0"),
	})
	bad := "charts: [unclosed"
	lock := writeLockFile(t, f.Directory, bad)
	buf := captureLog(t)

	err := f.UpdateHelms()
	if err == nil {
		t.Fatal("want error for corrupt lock")
	}
	if got := readFile(t, lock); got != bad {
		t.Errorf("corrupt lock overwritten: %q", got)
	}
	if s.calls != 0 {
		t.Errorf("fetch called %d times", s.calls)
	}
	if n := strings.Count(buf.String(), "parse "); n != 0 {
		t.Errorf("error also logged (%d times): %s", n, buf.String())
	}
	if again := f.flushHelmLock(); again != nil {
		t.Errorf("error reported twice: %v", again)
	}
}

func TestRecordHelmLock_FetchFailureKeepsExistingLock(t *testing.T) {
	stubHelmIndex(t, &indexStub{err: errors.New("boom")})
	f, _ := newLockDir(t, map[string]string{"helmfile.yaml": helmfileFor("https://charts.example.com", "app", "1.0.0")})
	existing := "# Managed by ghat. Pins classic Helm repository charts by digest.\ncharts:\n    - repository: https://elsewhere.example.com\n      chart: unrelated\n      version: 2.0.0\n      digest: sha256:" + lockHex + "\n"
	lock := writeLockFile(t, f.Directory, existing)
	buf := captureLog(t)

	if err := f.Action(ActionKube); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, lock); got != existing {
		t.Errorf("lock changed:\n%s", got)
	}
	if !strings.Contains(buf.String(), `"level":"warn"`) || !strings.Contains(buf.String(), "cannot fetch") {
		t.Errorf("no warning logged: %s", buf.String())
	}
}

func TestRecordHelmLock_FetchFailureMemoised(t *testing.T) {
	s := &indexStub{err: errors.New("boom")}
	stubHelmIndex(t, s)
	f, _ := newLockDir(t, map[string]string{"helmfile.yaml": "repositories:\n  - name: repo\n    url: https://charts.example.com\nreleases:\n" +
		"  - name: a\n    chart: repo/app\n    version: 1.0.0\n  - name: b\n    chart: repo/other\n    version: 1.0.0\n"})
	if err := f.UpdateHelms(); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 {
		t.Errorf("fetch calls = %d, want 1", s.calls)
	}
}
