package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	helmDigestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	helmDigestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

const helmfileOCI = `releases:
  - name: ociapp
    chart: oci://registry.example.com/charts/app
    version: 1.4.0
`

type helmStub struct {
	calls   int
	digest  string
	created time.Time
	err     error
}

func stubHelmDigest(t *testing.T, s *helmStub) {
	t.Helper()
	orig := helmDigestFunc
	helmDigestFunc = func(_ *Flags, repository, chart, version string) (string, time.Time, error) {
		s.calls++
		return s.digest, s.created, s.err
	}
	t.Cleanup(func() { helmDigestFunc = orig })
}

func writeHelmFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdateHelm_PinsOCI(t *testing.T) {
	stubHelmDigest(t, &helmStub{digest: helmDigestA})
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{}).UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(helmfileOCI, "version: 1.4.0", `version: "1.4.0@`+helmDigestA+`" # 1.4.0`, 1)
	if got := readFile(t, p); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestUpdateHelm_Idempotent(t *testing.T) {
	s := &helmStub{digest: helmDigestA}
	stubHelmDigest(t, s)
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	f := &Flags{}
	if err := f.UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	first := readFile(t, p)
	if err := f.UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if second := readFile(t, p); second != first {
		t.Errorf("second run changed the file:\n%s\n%s", first, second)
	}
	if err := f.movedTagsErr(); err != nil {
		t.Errorf("unexpected moved tag: %v", err)
	}
}

func TestUpdateHelm_StaleDigestIsMovedVersion(t *testing.T) {
	s := &helmStub{digest: helmDigestA}
	stubHelmDigest(t, s)
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{}).UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	pinned := readFile(t, p)

	s.digest = helmDigestB
	f := &Flags{}
	if err := f.UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != pinned {
		t.Errorf("moved version was rewritten:\n%s", got)
	}
	var moved *MovedTagsError
	if err := f.movedTagsErr(); !errors.As(err, &moved) || len(moved.Refs) != 1 {
		t.Fatalf("want one moved tag, got %v", err)
	}

	f = &Flags{AcceptMovedTags: true}
	if err := f.UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(pinned, helmDigestA, helmDigestB, 1)
	if got := readFile(t, p); got != want {
		t.Errorf("accepted pin not written:\n%s", got)
	}
}

func TestUpdateHelm_StableSkipsYoung(t *testing.T) {
	s := &helmStub{digest: helmDigestA, created: time.Now().Add(-24 * time.Hour)}
	stubHelmDigest(t, s)
	days := uint(7)
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{Stable: &days}).UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != helmfileOCI {
		t.Errorf("young chart was pinned:\n%s", got)
	}

	s.created = time.Now().Add(-30 * 24 * time.Hour)
	if err := (&Flags{Stable: &days}).UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, p), helmDigestA) {
		t.Error("old chart was not pinned")
	}

	// unknown created time: cannot tell, pin it
	s.created = time.Time{}
	p2 := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{Stable: &days}).UpdateHelm(p2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, p2), helmDigestA) {
		t.Error("undatable chart was not pinned")
	}
}

func TestUpdateHelm_SkipsUnwritableFormats(t *testing.T) {
	s := &helmStub{digest: helmDigestA}
	stubHelmDigest(t, s)
	files := map[string]string{
		"Chart.yaml": `apiVersion: v2
name: demo
version: 0.1.0
dependencies:
  - name: common
    version: 2.0.0
    repository: oci://registry.example.com/charts
`,
		"app.yaml": `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: one
spec:
  source:
    repoURL: oci://registry.example.com/charts
    chart: app
    targetRevision: 1.2.3
`,
		"main.tf": `resource "helm_release" "x" {
  name       = "a"
  repository = "oci://registry.example.com/charts"
  chart      = "app"
  version    = "1.2.3"
}
`,
	}
	for name, content := range files {
		p := writeHelmFile(t, name, content)
		if err := (&Flags{}).UpdateHelm(p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := readFile(t, p); got != content {
			t.Errorf("%s was modified:\n%s", name, got)
		}
	}
	if s.calls != 0 {
		t.Errorf("registry queried %d times for audit-only formats", s.calls)
	}
}

func TestUpdateHelm_SkipsHTTPSAndSuppressed(t *testing.T) {
	s := &helmStub{digest: helmDigestA}
	stubHelmDigest(t, s)
	content := `repositories:
  - name: prom
    url: https://prometheus-community.github.io/helm-charts
releases:
  - name: prom
    chart: prom/kube-prometheus-stack
    version: 55.0.0
  - name: ociapp
    chart: oci://registry.example.com/charts/app
    version: 1.4.0 # ghat:suppress:reason=pinned elsewhere
  - name: floating
    chart: oci://registry.example.com/charts/float
`
	p := writeHelmFile(t, "helmfile.yaml", content)
	if err := (&Flags{}).UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != content {
		t.Errorf("file modified:\n%s", got)
	}
	if s.calls != 0 {
		t.Errorf("registry queried %d times", s.calls)
	}
}

func TestUpdateHelm_DryRunWritesNothing(t *testing.T) {
	stubHelmDigest(t, &helmStub{digest: helmDigestA})
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{DryRun: true}).UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, p); got != helmfileOCI {
		t.Errorf("dry run wrote:\n%s", got)
	}
}

func TestUpdateHelm_LookupFailureLeavesFile(t *testing.T) {
	stubHelmDigest(t, &helmStub{err: errors.New("registry down")})
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{}).UpdateHelm(p); err != nil {
		t.Fatalf("lookup failure must not error: %v", err)
	}
	if got := readFile(t, p); got != helmfileOCI {
		t.Errorf("file changed:\n%s", got)
	}
}

func TestUpdateHelm_CRLFPreserved(t *testing.T) {
	stubHelmDigest(t, &helmStub{digest: helmDigestA})
	crlf := strings.ReplaceAll(helmfileOCI, "\n", "\r\n")
	p := writeHelmFile(t, "helmfile.yaml", crlf)
	f := &Flags{}
	if err := f.UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, p)
	if strings.Count(got, "\n") != strings.Count(got, "\r\n") {
		t.Errorf("bare LF introduced: %q", got)
	}
	if !strings.Contains(got, helmDigestA) {
		t.Errorf("not pinned: %q", got)
	}
	if err := f.UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if readFile(t, p) != got {
		t.Error("second run changed the CRLF file")
	}
}

func TestUpdateKubes_RunsHelm(t *testing.T) {
	stubHelmDigest(t, &helmStub{digest: helmDigestA})
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	f := &Flags{Entries: []string{p}}
	if err := f.UpdateKubes(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, p), helmDigestA) {
		t.Error("UpdateKubes did not pin the helm chart")
	}
}
