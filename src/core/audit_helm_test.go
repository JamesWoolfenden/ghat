package core

import (
	"strings"
	"testing"
)

func helmFindings(path, body string, extra ...string) []sourceFinding {
	return findHelmSources(path, []byte(body), allowedHostSet(extra))
}

func wantOne(t *testing.T, got []sourceFinding, risk bool, subs ...string) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("want 1 finding, got %d: %v", len(got), got)
	}
	if got[0].Risk != risk {
		t.Errorf("Risk = %v, want %v: %v", got[0].Risk, risk, got[0])
	}
	for _, s := range subs {
		if !strings.Contains(got[0].String(), s) {
			t.Errorf("finding %q lacks %q", got[0].String(), s)
		}
	}
}

func TestFindHelmSources_Range(t *testing.T) {
	tf := "resource \"helm_release\" \"r\" {\n  chart      = \"redis\"\n  repository = \"https://charts.example.com\"\n  version    = \"~> 1.2\"\n}\n"
	wantOne(t, helmFindings("main.tf", tf, "charts.example.com"), true, "range", "~> 1.2", "redis", "main.tf")
}

func TestFindHelmSources_NoVersion(t *testing.T) {
	y := "releases:\n  - name: a\n    chart: oci://registry.example.com/charts/app\n"
	wantOne(t, helmFindings("helmfile.yaml", y, "registry.example.com"), true, "no version", "app")
}

func TestFindHelmSources_PlainHTTP(t *testing.T) {
	y := "dependencies:\n  - name: pg\n    version: 1.0.0\n    repository: http://charts.example.com\n"
	wantOne(t, helmFindings("Chart.yaml", y, "charts.example.com"), true, "http://", "pg")
}

func TestFindHelmSources_UnpinnedOCI(t *testing.T) {
	y := "releases:\n  - name: a\n    chart: oci://registry.example.com/charts/app\n    version: 1.4.0\n"
	wantOne(t, helmFindings("helmfile.yaml", y, "registry.example.com"), true, "digest", "app")
	// Chart.yaml cannot take a digest, so a plain version is not a finding.
	c := "dependencies:\n  - name: app\n    version: 1.4.0\n    repository: oci://registry.example.com/charts\n"
	if got := helmFindings("Chart.yaml", c, "registry.example.com"); len(got) != 0 {
		t.Errorf("Chart.yaml OCI version: %v", got)
	}
}

func TestFindHelmSources_ProxyHostInfo(t *testing.T) {
	c := "dependencies:\n  - name: app\n    version: 1.4.0\n    repository: oci://proxy.example.net/charts\n"
	wantOne(t, helmFindings("Chart.yaml", c), false, "digest", "proxy.example.net", "app")
}

func TestFindHelmSources_Suppressed(t *testing.T) {
	c := "dependencies:\n  - name: app\n    version: ^1.0.0 # ghat:suppress\n    repository: http://x.example.net\n"
	if got := helmFindings("Chart.yaml", c); len(got) != 0 {
		t.Errorf("suppressed: %v", got)
	}
}

func TestFindHelmSources_PinnedClean(t *testing.T) {
	y := "releases:\n  - name: a\n    chart: oci://registry.example.com/charts/app\n    version: 1.4.0@" + helmTestDigest + "\n"
	if got := helmFindings("helmfile.yaml", y); len(got) != 0 {
		t.Errorf("pinned: %v", got)
	}
}
