package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const lockGapHelmfile = "repositories:\n  - name: b\n    url: https://charts.example.com\nreleases:\n  - name: r\n    chart: b/redis\n    version: 1.2.3\n"

const lockGapDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestFindHelmLockGaps_Missing(t *testing.T) {
	// positive control: the file is recognised and yields a ref
	if refs := AnalyzeHelm("helmfile.yaml", []byte(lockGapHelmfile)); len(refs) != 1 || !helmLockEligible(refs[0]) {
		t.Fatalf("fixture not eligible: %+v", refs)
	}
	got := findHelmLockGaps("helmfile.yaml", []byte(lockGapHelmfile), &HelmLock{})
	wantOne(t, got, true, "redis", "1.2.3", HelmLockFile, "ghat kube")
}

func TestFindHelmLockGaps_Recorded(t *testing.T) {
	l := &HelmLock{}
	l.Set(HelmLockEntry{Repository: "https://charts.example.com", Chart: "redis", Version: "1.2.3", Digest: lockGapDigest})
	if _, ok := l.Lookup("https://charts.example.com", "redis", "1.2.3"); !ok {
		t.Fatal("control: lookup should hit")
	}
	if got := findHelmLockGaps("helmfile.yaml", []byte(lockGapHelmfile), l); len(got) != 0 {
		t.Fatalf("want none, got %v", got)
	}
}

func TestFindHelmLockGaps_Ineligible(t *testing.T) {
	cases := map[string]string{
		"http":       strings.Replace(lockGapHelmfile, "https://", "http://", 1),
		"range":      strings.Replace(lockGapHelmfile, "1.2.3", "~1.2.0", 1),
		"no version": strings.Replace(lockGapHelmfile, "    version: 1.2.3\n", "", 1),
		"suppressed": strings.Replace(lockGapHelmfile, "1.2.3", "1.2.3 # ghat:suppress", 1),
		"userinfo":   strings.Replace(lockGapHelmfile, "https://", "https://u:p@", 1),
		"oci":        "releases:\n  - name: r\n    chart: oci://registry.example.com/charts/app\n    version: 1.2.3\n",
	}
	for name, y := range cases {
		t.Run(name, func(t *testing.T) {
			if len(AnalyzeHelm("helmfile.yaml", []byte(y))) == 0 {
				t.Fatal("control: fixture yields no refs, test would pass vacuously")
			}
			if got := findHelmLockGaps("helmfile.yaml", []byte(y), &HelmLock{}); len(got) != 0 {
				t.Fatalf("want none, got %v", got)
			}
		})
	}
}

const chartYamlHTTPS = "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n  - name: redis\n    version: \"~1.2.0\"\n    repository: https://charts.example.com\n"

func chartLockWith(version string) []byte {
	return []byte("dependencies:\n  - name: redis\n    repository: https://charts.example.com/\n    version: " + version + "\n")
}

func TestFindChartLockSources_NoLock(t *testing.T) {
	if !IsHelmFile("Chart.yaml", []byte(chartYamlHTTPS)) {
		t.Fatal("control: Chart.yaml not recognised")
	}
	got := findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), nil, false)
	wantOne(t, got, true, "Chart.lock", "Chart.yaml")
}

func TestFindChartLockSources_Missing_dependency(t *testing.T) {
	other := []byte("dependencies:\n  - name: postgres\n    repository: https://charts.example.com\n    version: 1.2.5\n")
	wantOne(t, findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), other, true), true, "redis")
	// same name, different repository is also absent
	wrongRepo := []byte("dependencies:\n  - name: redis\n    repository: https://evil.example.com\n    version: 1.2.5\n")
	wantOne(t, findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), wrongRepo, true), true, "redis")
	if got := findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), chartLockWith("1.2.5"), true); len(got) != 0 {
		t.Fatalf("control: matching lock should be clean, got %v", got)
	}
}

func TestFindChartLockSources_VersionOutsideConstraint(t *testing.T) {
	wantOne(t, findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), chartLockWith("1.3.0"), true), true, "redis", "1.3.0", "~1.2.0")
	if got := findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), chartLockWith("1.2.5"), true); len(got) != 0 {
		t.Fatalf("want none, got %v", got)
	}
}

func TestFindChartLockSources_OCIOnlyNoLockNeeded(t *testing.T) {
	y := "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n  - name: a\n    version: 1.0.0\n    repository: oci://registry.example.com/charts\n  - name: b\n    version: 1.0.0\n    repository: file://../b\n"
	if refs := AnalyzeHelm("Chart.yaml", []byte(y)); len(refs) == 0 && !IsHelmFile("Chart.yaml", []byte(y)) {
		t.Fatal("control: fixture not recognised")
	}
	if got := findChartLockSources("Chart.yaml", []byte(y), nil, false); len(got) != 0 {
		t.Fatalf("want none, got %v", got)
	}
	// control: adding an https dep makes the missing lock a finding
	if got := findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), nil, false); len(got) != 1 {
		t.Fatalf("control: want 1, got %v", got)
	}
}

func TestFindChartLockSources_UnparseableConstraintSkipped(t *testing.T) {
	y := strings.Replace(chartYamlHTTPS, "~1.2.0", "not a constraint", 1)
	if got := findChartLockSources("Chart.yaml", []byte(y), chartLockWith("1.3.0"), true); len(got) != 0 {
		t.Fatalf("want none, got %v", got)
	}
	// control: a parseable constraint with the same lock is flagged
	if got := findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), chartLockWith("1.3.0"), true); len(got) != 1 {
		t.Fatalf("control: want 1, got %v", got)
	}
	// an unparseable locked version is skipped too
	if got := findChartLockSources("Chart.yaml", []byte(chartYamlHTTPS), chartLockWith("garbage"), true); len(got) != 0 {
		t.Fatalf("want none for bad locked version, got %v", got)
	}
}

func TestScanDependencySources_HelmLock(t *testing.T) {
	orig := helmIndexFetch
	helmIndexFetch = func(string) (*helmIndex, error) {
		t.Error("audit must not touch the network")
		return nil, os.ErrInvalid
	}
	defer func() { helmIndexFetch = orig }()

	dir := t.TempDir()
	hf := filepath.Join(dir, "helmfile.yaml")
	if err := os.WriteFile(hf, []byte(lockGapHelmfile), 0o644); err != nil {
		t.Fatal(err)
	}
	scan := func() []sourceFinding {
		f := NewFlags()
		f.Directory = dir
		f.Entries = []string{hf}
		return f.scanDependencySources()
	}
	got := scan()
	wantOne(t, got, true, "redis", HelmLockFile)

	lockPath := filepath.Join(dir, filepath.FromSlash(HelmLockFile))
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	l := &HelmLock{}
	l.Set(HelmLockEntry{Repository: "https://charts.example.com", Chart: "redis", Version: "1.2.3", Digest: lockGapDigest})
	data, _ := l.Render()
	if err := os.WriteFile(lockPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := scan(); len(got) != 0 {
		t.Fatalf("with lock want none, got %v", got)
	}

	// corrupt lock: one finding for the whole scan, even with two helm files
	if err := os.WriteFile(lockPath, []byte("charts: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hf2 := filepath.Join(dir, "sub", "helmfile.yaml")
	_ = os.MkdirAll(filepath.Dir(hf2), 0o755)
	_ = os.WriteFile(hf2, []byte(lockGapHelmfile), 0o644)
	f := NewFlags()
	f.Directory = dir
	f.Entries = []string{hf, hf2}
	got = f.scanDependencySources()
	wantOne(t, got, true, "unreadable", HelmLockFile)
	if strings.Contains(got[0].Msg, dir) {
		t.Errorf("message leaks path: %s", got[0].Msg)
	}
}

func TestScanDependencySources_ChartLock(t *testing.T) {
	dir := t.TempDir()
	cy := filepath.Join(dir, "Chart.yaml")
	_ = os.WriteFile(cy, []byte(chartYamlHTTPS), 0o644)
	f := NewFlags()
	f.Directory = dir
	f.Entries = []string{cy}
	count := func() int {
		n := 0
		for _, s := range f.scanDependencySources() {
			if strings.Contains(s.Msg, "Chart.lock") {
				n++
			}
		}
		return n
	}
	if count() != 1 {
		t.Fatalf("want missing Chart.lock finding")
	}
	_ = os.WriteFile(filepath.Join(dir, "Chart.lock"), chartLockWith("1.3.0"), 0o644)
	if count() != 1 {
		t.Fatalf("want drift finding")
	}
	_ = os.WriteFile(filepath.Join(dir, "Chart.lock"), chartLockWith("1.2.5"), 0o644)
	if count() != 0 {
		t.Fatalf("want clean")
	}
}

func TestFindChartLockSources_NoCredentialsInMessages(t *testing.T) {
	y := "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n  - name: redis\n    version: \"~1.2.0\"\n    repository: https://user:pass@charts.example.com/x\n"
	other := []byte("dependencies:\n  - name: postgres\n    repository: https://charts.example.com\n    version: 1.2.5\n")
	got := findChartLockSources("Chart.yaml", []byte(y), other, true)
	if len(got) != 1 { // positive control
		t.Fatalf("want 1 finding, got %v", got)
	}
	for _, s := range got {
		if strings.Contains(s.Msg, "pass") || strings.Contains(s.Msg, "user:") {
			t.Errorf("message leaks credentials: %s", s.Msg)
		}
	}
}
