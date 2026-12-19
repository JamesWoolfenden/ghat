package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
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
	s := &helmStub{digest: helmDigestA}
	stubHelmDigest(t, s)
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{DryRun: true}).UpdateHelm(p); err != nil {
		t.Fatal(err)
	}
	if s.calls != 1 {
		t.Errorf("stub reached %d times, want 1", s.calls)
	}
	if got := readFile(t, p); got != helmfileOCI {
		t.Errorf("dry run wrote:\n%s", got)
	}
}

func TestUpdateHelm_LookupFailureLeavesFile(t *testing.T) {
	s := &helmStub{err: errors.New("registry down")}
	stubHelmDigest(t, s)
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := (&Flags{}).UpdateHelm(p); err != nil {
		t.Fatalf("lookup failure must not error: %v", err)
	}
	if s.calls != 1 {
		t.Errorf("stub reached %d times, want 1", s.calls)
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
	want := "releases:\r\n  - name: ociapp\r\n    chart: oci://registry.example.com/charts/app\r\n    version: \"1.4.0@" + helmDigestA + "\" # 1.4.0\r\n"
	if got != want {
		t.Errorf("got %q want %q", got, want)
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

func TestHelmCreatedTime(t *testing.T) {
	ann := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	cfgT := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	manifest := func(v string) *v1.Manifest {
		return &v1.Manifest{Annotations: map[string]string{"org.opencontainers.image.created": v}}
	}
	cfg := &v1.ConfigFile{Created: v1.Time{Time: cfgT}}
	tests := []struct {
		name string
		m    *v1.Manifest
		c    *v1.ConfigFile
		want time.Time
	}{
		{"annotation wins", manifest("2026-03-01T10:00:00Z"), cfg, ann},
		{"annotation only", manifest("2026-03-01T10:00:00Z"), nil, ann},
		{"no annotation falls back to config", &v1.Manifest{}, cfg, cfgT},
		{"nil manifest falls back to config", nil, cfg, cfgT},
		{"unparsable annotation falls back to config", manifest("yesterday"), cfg, cfgT},
		{"unparsable annotation, no config", manifest("yesterday"), nil, time.Time{}},
		{"neither", &v1.Manifest{}, &v1.ConfigFile{}, time.Time{}},
		{"nothing", nil, nil, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := helmCreatedTime(tt.m, tt.c); !got.Equal(tt.want) {
				t.Errorf("got %v want %v", got, tt.want)
			}
		})
	}
}

func TestActionKube_SingleFileHelm(t *testing.T) {
	s := &helmStub{digest: helmDigestA}
	stubHelmDigest(t, s)

	// helmfile: helm path only, pinned, no error.
	p := writeHelmFile(t, "helmfile.yaml", helmfileOCI)
	if err := executeAction(ActionKube, &Flags{File: p}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, p), helmDigestA) || s.calls != 1 {
		t.Errorf("helmfile not pinned via UpdateHelm (calls=%d):\n%s", s.calls, readFile(t, p))
	}

	// Terraform: UpdateKube would fail to parse it as YAML, so no error proves it was skipped.
	tf := `resource "helm_release" "x" {
  repository = "oci://registry.example.com/charts"
  chart      = "app"
  version    = "1.2.3"
}
`
	tp := writeHelmFile(t, "main.tf", tf)
	if err := executeAction(ActionKube, &Flags{File: tp}); err != nil {
		t.Fatalf("helm-only file went through UpdateKube: %v", err)
	}

	// Plain kube manifest keeps the old path and never touches helm.
	s.calls = 0
	kube := "apiVersion: v1\nkind: Pod\nmetadata:\n  name: x\nspec:\n  containers:\n    - name: a\n      image: $(IMG)\n"
	kp := writeHelmFile(t, "pod.yaml", kube)
	if err := executeAction(ActionKube, &Flags{File: kp}); err != nil {
		t.Fatal(err)
	}
	if s.calls != 0 || readFile(t, kp) != kube {
		t.Errorf("kube manifest changed or reached helm (calls=%d)", s.calls)
	}
}
