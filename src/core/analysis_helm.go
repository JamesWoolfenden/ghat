package core

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"gopkg.in/yaml.v3"
)

// HelmSource says which kind of file a chart reference was read from.
type HelmSource string

// The files ghat reads chart references from.
const (
	HelmSourceChartYAML HelmSource = "chart-yaml"
	HelmSourceHelmfile  HelmSource = "helmfile"
	HelmSourceArgoCD    HelmSource = "argocd"
	HelmSourceTerraform HelmSource = "terraform"
)

// HelmChartRef is one Helm chart reference, with the facts a pinning check
// needs. Values are as written. No network calls are made to produce it.
type HelmChartRef struct {
	Source                     HelmSource
	Repository, Chart, Version string
	// IsOCI: the chart comes from an oci:// registry.
	IsOCI bool
	// IsDigestPinned: the version carries an @sha256:... digest.
	IsDigestPinned bool
	// IsRange: the version is empty or a range or wildcard, so it floats.
	IsRange bool
	// Insecure: the repository is an http:// URL.
	Insecure bool
	// Suppressed: the version line carries # ghat:suppress.
	Suppressed bool
	// Digest is the sha256:... digest when IsDigestPinned.
	Digest string
	// Line is the 1-based line of the version value, 0 if unknown.
	Line int
}

var (
	argoAppRe    = regexp.MustCompile(`(?m)^\s*kind:\s*Application\s*$`)
	argoAPIRe    = regexp.MustCompile(`argoproj\.io/`)
	helmDigestRe = regexp.MustCompile(`@(sha256:[0-9a-fA-F]{64})$`)
)

func helmBase(path string) string { return strings.ToLower(filepath.Base(path)) }

// IsHelmFile reports whether path is a file AnalyzeHelm reads: Chart.yaml, a
// helmfile, an Argo CD Application manifest, or Terraform with helm_release.
func IsHelmFile(path string, content []byte) bool {
	base := helmBase(path)
	switch {
	case base == "chart.yaml":
		return true
	case base == "helmfile.yaml" || base == "helmfile.yml":
		return true
	case strings.HasSuffix(base, ".tf"):
		return bytes.Contains(content, []byte("helm_release"))
	case strings.HasSuffix(base, ".yaml") || strings.HasSuffix(base, ".yml"):
		return argoAPIRe.Match(content) && argoAppRe.Match(content)
	}
	return false
}

// AnalyzeHelm returns the chart references in a Chart.yaml, helmfile, Argo CD
// Application manifest or Terraform file. Content that does not parse, and
// references built from variables, yield nothing.
func AnalyzeHelm(path string, content []byte) []HelmChartRef {
	base := helmBase(path)
	switch {
	case base == "chart.yaml":
		return analyzeChartYAML(content)
	case base == "helmfile.yaml" || base == "helmfile.yml":
		return analyzeHelmfile(content)
	case strings.HasSuffix(base, ".tf"):
		return analyzeHelmTerraform(content)
	case strings.HasSuffix(base, ".yaml") || strings.HasSuffix(base, ".yml"):
		return analyzeArgo(content)
	}
	return nil
}

// newHelmRef fills the derived fields from the raw values.
func newHelmRef(src HelmSource, repo, chart, version string, line int, lines []string) HelmChartRef {
	r := HelmChartRef{Source: src, Repository: repo, Chart: chart, Version: version, Line: line}
	r.IsOCI = strings.HasPrefix(repo, "oci://") || strings.HasPrefix(chart, "oci://")
	r.Insecure = strings.HasPrefix(repo, "http://")
	if m := helmDigestRe.FindStringSubmatch(version); m != nil {
		r.IsDigestPinned, r.Digest = true, m[1]
	}
	r.IsRange = helmIsRange(version)
	if line > 0 && line <= len(lines) {
		r.Suppressed = isSuppressed(lines[line-1])
	}
	return r
}

func helmIsRange(version string) bool {
	v := strings.TrimSpace(version)
	if i := strings.Index(v, "@"); i >= 0 {
		v = v[:i]
	}
	return v == "" || strings.ContainsAny(v, "~^><*xX, ") || strings.Contains(v, "||")
}

func yamlDocs(content []byte) []*yaml.Node {
	dec := yaml.NewDecoder(bytes.NewReader(content))
	var docs []*yaml.Node
	for {
		var n yaml.Node
		if err := dec.Decode(&n); err != nil {
			return docs // io.EOF or a parse error: keep what parsed
		}
		if len(n.Content) > 0 {
			docs = append(docs, n.Content[0])
		}
	}
}

// yamlKey returns the value node for key in a mapping node.
func yamlKey(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func yamlStr(m *yaml.Node, key string) (string, int) {
	n := yamlKey(m, key)
	if n == nil || n.Kind != yaml.ScalarNode {
		return "", 0
	}
	return n.Value, n.Line
}

func analyzeChartYAML(content []byte) []HelmChartRef {
	lines := strings.Split(string(content), "\n")
	var out []HelmChartRef
	for _, doc := range yamlDocs(content) {
		deps := yamlKey(doc, "dependencies")
		if deps == nil || deps.Kind != yaml.SequenceNode {
			continue
		}
		for _, d := range deps.Content {
			name, _ := yamlStr(d, "name")
			repo, _ := yamlStr(d, "repository")
			ver, line := yamlStr(d, "version")
			if name == "" || strings.HasPrefix(repo, "file://") {
				continue
			}
			out = append(out, newHelmRef(HelmSourceChartYAML, repo, name, ver, line, lines))
		}
	}
	return out
}

func analyzeHelmfile(content []byte) []HelmChartRef {
	lines := strings.Split(string(content), "\n")
	var out []HelmChartRef
	for _, doc := range yamlDocs(content) {
		repos := map[string]string{}
		if rs := yamlKey(doc, "repositories"); rs != nil && rs.Kind == yaml.SequenceNode {
			for _, r := range rs.Content {
				n, _ := yamlStr(r, "name")
				u, _ := yamlStr(r, "url")
				if n != "" {
					repos[n] = u
				}
			}
		}
		rels := yamlKey(doc, "releases")
		if rels == nil || rels.Kind != yaml.SequenceNode {
			continue
		}
		for _, rel := range rels.Content {
			chart, _ := yamlStr(rel, "chart")
			ver, line := yamlStr(rel, "version")
			var repo, name string
			switch {
			case strings.HasPrefix(chart, "oci://"):
				i := strings.LastIndex(chart, "/")
				repo, name = chart[:i], chart[i+1:]
			default:
				prefix, rest, ok := strings.Cut(chart, "/")
				url, known := repos[prefix]
				if !ok || !known || strings.HasPrefix(chart, ".") {
					continue // local path or unknown repository
				}
				repo, name = url, rest
			}
			out = append(out, newHelmRef(HelmSourceHelmfile, repo, name, ver, line, lines))
		}
	}
	return out
}

func isArgoApplication(doc *yaml.Node) bool {
	kind, _ := yamlStr(doc, "kind")
	api, _ := yamlStr(doc, "apiVersion")
	return kind == "Application" && strings.HasPrefix(api, "argoproj.io/")
}

func analyzeArgo(content []byte) []HelmChartRef {
	lines := strings.Split(string(content), "\n")
	var out []HelmChartRef
	for _, doc := range yamlDocs(content) {
		if !isArgoApplication(doc) {
			continue
		}
		spec := yamlKey(doc, "spec")
		var sources []*yaml.Node
		if s := yamlKey(spec, "source"); s != nil {
			sources = append(sources, s)
		}
		if ss := yamlKey(spec, "sources"); ss != nil && ss.Kind == yaml.SequenceNode {
			sources = append(sources, ss.Content...)
		}
		for _, s := range sources {
			chart, _ := yamlStr(s, "chart")
			if chart == "" {
				continue
			}
			repo, _ := yamlStr(s, "repoURL")
			ver, line := yamlStr(s, "targetRevision")
			out = append(out, newHelmRef(HelmSourceArgoCD, repo, chart, ver, line, lines))
		}
	}
	return out
}

// tfLiteral returns the plain string value of an attribute expression, ok
// false when it is not a literal (a variable, local or interpolation).
func tfLiteral(a *hclsyntax.Attribute) (string, bool) {
	if a == nil {
		return "", true
	}
	v, diags := a.Expr.Value(nil)
	if diags.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type().FriendlyName() != "string" {
		return "", false
	}
	return v.AsString(), true
}

func analyzeHelmTerraform(content []byte) []HelmChartRef {
	f, _ := hclsyntax.ParseConfig(content, "", hcl.Pos{Line: 1, Column: 1})
	if f == nil {
		return nil
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return nil
	}
	lines := strings.Split(string(content), "\n")
	var out []HelmChartRef
	for _, b := range body.Blocks {
		if b.Type != "resource" || len(b.Labels) < 1 || b.Labels[0] != "helm_release" {
			continue
		}
		repo, rok := tfLiteral(b.Body.Attributes["repository"])
		chart, cok := tfLiteral(b.Body.Attributes["chart"])
		if !rok || !cok || chart == "" {
			continue
		}
		ver, line := "", 0
		if a := b.Body.Attributes["version"]; a != nil {
			line = a.Expr.Range().Start.Line
			if s, ok := tfLiteral(a); ok {
				ver = s
			} else {
				ver = strings.TrimSpace(string(a.Expr.Range().SliceBytes(content)))
			}
		}
		r := newHelmRef(HelmSourceTerraform, repo, chart, ver, line, lines)
		if a := b.Body.Attributes["version"]; a != nil {
			if _, ok := tfLiteral(a); !ok {
				r.IsRange = true // not a known value, so it can't be treated as pinned
			}
		}
		out = append(out, r)
	}
	return out
}
