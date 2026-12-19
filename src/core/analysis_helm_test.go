package core

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func helmFixture(t *testing.T, name string) (string, []byte) {
	t.Helper()
	p := filepath.Join("testdata", "helm", name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, b
}

func checkHelm(t *testing.T, name string, want []HelmChartRef) {
	t.Helper()
	p, b := helmFixture(t, name)
	got := AnalyzeHelm(p, b)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AnalyzeHelm(%s)\n got: %+v\nwant: %+v", name, got, want)
	}
}

const helmTestDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestAnalyzeHelm_ChartYamlDeps(t *testing.T) {
	checkHelm(t, "Chart.yaml", []HelmChartRef{
		{Source: HelmSourceChartYAML, Repository: "https://charts.bitnami.com/bitnami", Chart: "redis", Version: "18.2.1", Line: 6},
		{Source: HelmSourceChartYAML, Repository: "http://insecure.example.com/charts", Chart: "postgresql", Version: "^12.0.0", IsRange: true, Insecure: true, Line: 9},
		{Source: HelmSourceChartYAML, Repository: "oci://registry.example.com/charts", Chart: "common", Version: "2.0.0@" + helmTestDigest, IsOCI: true, IsDigestPinned: true, Digest: helmTestDigest, Line: 12},
		{Source: HelmSourceChartYAML, Repository: "https://example.com/charts", Chart: "vendored", Version: "1.0.0", Suppressed: true, Line: 18},
	})
}

func TestAnalyzeHelm_Helmfile(t *testing.T) {
	checkHelm(t, "helmfile.yaml", []HelmChartRef{
		{Source: HelmSourceHelmfile, Repository: "https://prometheus-community.github.io/helm-charts", Chart: "kube-prometheus-stack", Version: "55.0.0", Line: 7},
		{Source: HelmSourceHelmfile, Repository: "https://prometheus-community.github.io/helm-charts", Chart: "node-exporter", IsRange: true},
		{Source: HelmSourceHelmfile, Repository: "oci://registry.example.com/charts", Chart: "app", Version: "1.4.0", IsOCI: true, Line: 12},
	})
}

func TestAnalyzeHelm_ArgoApplication(t *testing.T) {
	checkHelm(t, "argocd.yaml", []HelmChartRef{
		{Source: HelmSourceArgoCD, Repository: "https://charts.example.com", Chart: "nginx", Version: "15.0.0", Line: 9},
		{Source: HelmSourceArgoCD, Repository: "oci://registry.example.com/charts", Chart: "app", Version: "1.*", IsOCI: true, IsRange: true, Line: 22},
	})
}

func TestAnalyzeHelm_TerraformHelmRelease(t *testing.T) {
	checkHelm(t, "helm_release.tf", []HelmChartRef{
		{Source: HelmSourceTerraform, Repository: "https://charts.example.com", Chart: "nginx", Version: "1.2.3", Line: 5},
		{Source: HelmSourceTerraform, Repository: "https://charts.example.com", Chart: "redis", Version: "~> 1.2", IsRange: true, Line: 12},
		{Source: HelmSourceTerraform, Repository: "oci://registry.example.com/charts", Chart: "app", IsOCI: true, IsRange: true},
		{Source: HelmSourceTerraform, Repository: "https://charts.example.com", Chart: "supp", Version: "1.0.0", Suppressed: true, Line: 32},
	})
}

func TestAnalyzeHelm_Suppressed(t *testing.T) {
	src := []byte("dependencies:\n  - name: a\n    repository: https://x.io\n    version: 1.0.0 # ghat:suppress\n")
	got := AnalyzeHelm("Chart.yaml", src)
	if len(got) != 1 || !got[0].Suppressed || got[0].Line != 4 {
		t.Errorf("got %+v", got)
	}
}

func TestIsHelmFile(t *testing.T) {
	argo := []byte("apiVersion: argoproj.io/v1alpha1\nkind: Application\n")
	cases := []struct {
		path    string
		content []byte
		want    bool
	}{
		{"x/Chart.yaml", nil, true},
		{"helmfile.yaml", nil, true},
		{"helmfile.yml", nil, true},
		{"app.yaml", argo, true},
		{"app.yaml", []byte("kind: Deployment\n"), false},
		{"main.tf", []byte(`resource "helm_release" "a" {}`), true},
		{"main.tf", []byte(`resource "aws_s3_bucket" "a" {}`), false},
		{"values.yaml", nil, false},
	}
	for _, c := range cases {
		if got := IsHelmFile(c.path, c.content); got != c.want {
			t.Errorf("IsHelmFile(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestAnalyzeHelm_NoNetwork(t *testing.T) {
	noNetwork(t)
	for _, n := range []string{"Chart.yaml", "helmfile.yaml", "argocd.yaml", "helm_release.tf"} {
		p, b := helmFixture(t, n)
		if len(AnalyzeHelm(p, b)) == 0 {
			t.Errorf("%s: no refs", n)
		}
	}
}

func TestHelmIsRange(t *testing.T) {
	for v, want := range map[string]bool{
		"~> 1.2": true, "^1.2.0": true, ">=1": true, "*": true, "": true, "1.2.x": true, "1.x": true, "x": true, "1.2.X": true,
		"1.2.3": false, "v1.2.3": false, "1.0.0-linux": false, "2.0.0-hotfix": false, "1.2.3@" + helmTestDigest: false,
	} {
		if got := helmIsRange(v); got != want {
			t.Errorf("helmIsRange(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestAnalyzeHelm_BadDocBetweenApps(t *testing.T) {
	src := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nspec:\n  source:\n    repoURL: https://a.io\n    chart: a\n    targetRevision: 1.0.0\n" +
		"---\nkind: [unclosed\n  {{ templated\n---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nspec:\n  source:\n    repoURL: https://b.io\n    chart: b\n    targetRevision: 2.0.0\n"
	got := AnalyzeHelm("app.yaml", []byte(src))
	if len(got) != 2 || got[0].Chart != "a" || got[1].Chart != "b" || got[1].Line != 18 {
		t.Errorf("got %+v", got)
	}
}

func TestAnalyzeHelm_CRLF(t *testing.T) {
	for _, n := range []string{"Chart.yaml", "helmfile.yaml", "argocd.yaml", "helm_release.tf"} {
		p, b := helmFixture(t, n)
		lf := bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		crlf := bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
		want, got := AnalyzeHelm(p, lf), AnalyzeHelm(p, crlf)
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: CRLF differs\n got: %+v\nwant: %+v", n, got, want)
		}
	}
}

// TestHelmDigestWritable asserts the "Verified digest syntax" table in the
// helm chart pinning design: only formats with evidence of digest support are
// writable, and anything unknown is not.
func TestHelmDigestWritable(t *testing.T) {
	cases := map[HelmSource]bool{
		HelmSourceChartYAML: false, // dependencies[].version is semver only (helm/helm#32133)
		HelmSourceHelmfile:  true,  // version: "<ver>@sha256:..." since helmfile v1.3.0 (helmfile#2398)
		HelmSourceArgoCD:    false, // Helm-OCI source passes digest as --version (argo-cd#25078)
		HelmSourceTerraform: false, // helm_release digest unsupported (terraform-provider-helm#1596)
		HelmSource("other"): false,
		HelmSource(""):      false,
	}
	for src, want := range cases {
		if got := helmDigestWritable(src); got != want {
			t.Errorf("helmDigestWritable(%q) = %v, want %v", src, got, want)
		}
	}
}

func TestHelmDigestForm(t *testing.T) {
	oci := func(src HelmSource, ver string) HelmChartRef {
		return HelmChartRef{Source: src, Repository: "oci://ghcr.io/org/charts", Chart: "app", Version: ver, IsOCI: true}
	}
	other := "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	cases := []struct {
		name               string
		ref                HelmChartRef
		digest             string
		wantField, wantVal string
	}{
		{"helmfile version", oci(HelmSourceHelmfile, "1.2.3"), helmTestDigest, "version", "1.2.3@" + helmTestDigest},
		{"helmfile repin replaces old digest", oci(HelmSourceHelmfile, "1.2.3@"+other), helmTestDigest, "version", "1.2.3@" + helmTestDigest},
		{"helmfile no version", oci(HelmSourceHelmfile, ""), helmTestDigest, "version", "@" + helmTestDigest},
		{"helmfile not oci", HelmChartRef{Source: HelmSourceHelmfile, Repository: "https://charts.example.com", Chart: "app", Version: "1.2.3"}, helmTestDigest, "", ""},
		{"helmfile bad digest", oci(HelmSourceHelmfile, "1.2.3"), "sha256:abc", "", ""},
		{"helmfile no algorithm", oci(HelmSourceHelmfile, "1.2.3"), helmTestDigest[len("sha256:"):], "", ""},
		{"chart-yaml not writable", oci(HelmSourceChartYAML, "1.2.3"), helmTestDigest, "", ""},
		{"argocd not writable", oci(HelmSourceArgoCD, "1.2.3"), helmTestDigest, "", ""},
		{"terraform not writable", oci(HelmSourceTerraform, "1.2.3"), helmTestDigest, "", ""},
	}
	for _, c := range cases {
		field, val := helmDigestForm(c.ref.Source, c.ref, c.digest)
		if field != c.wantField || val != c.wantVal {
			t.Errorf("%s: helmDigestForm = (%q, %q), want (%q, %q)", c.name, field, val, c.wantField, c.wantVal)
		}
	}
}
