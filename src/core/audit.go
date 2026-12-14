package core

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/rs/zerolog/log"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"gopkg.in/yaml.v3"
)

var (
	usesRe     = regexp.MustCompile(`uses:\s*["']?([^\s"'#]+)`)
	shaRe      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ghRepoRe   = regexp.MustCompile(`github\.com[:/]([\w.-]+)/([\w.-]+)`)
	tfSourceRe = regexp.MustCompile(`source\s*=\s*"([^"]+)"`)
)

const (
	SourceGo        = "go"
	SourceGHA       = "gha"
	SourcePreCommit = "pre-commit"
	SourceTerraform = "terraform"
)

var allSources = []string{SourceGo, SourceGHA, SourcePreCommit, SourceTerraform, SourceNpm, SourcePypi, SourceCargo, SourceGem}

type dep struct {
	source     string
	label      string
	owner      string
	repo       string
	pinnedSHA  string // the SHA *we* have pinned this dep to, if any
	pinnedTag  string // the "# tag" comment beside the pin, if any
	version    string // the version a manifest requires (Go modules, Terraform providers), if known
	ref        string // the tag or SHA a Terraform module source pins, if any
	refSHA     string // ref resolved to a commit, when it was a tag
	tfProvider bool   // a Terraform provider: advisory check only, no repo audit
	skip       string
}

type auditResult struct {
	source     string
	label      string
	repo       string
	skipped    string
	scanned    int
	total      int
	unpinned   []string
	suppressed int // refs skipped via # ghat:suppress in the dep's own workflows
	checks     []checkResult
	bucket     string
}

func (f *Flags) Audit() error {
	sources := f.Sources
	if len(sources) == 0 {
		sources = allSources
	}

	var deps []dep
	for _, s := range sources {
		switch s {
		case SourceGo:
			deps = append(deps, f.collectGoDeps()...)
		case SourceGHA:
			deps = append(deps, f.collectGHADeps()...)
		case SourcePreCommit:
			deps = append(deps, f.collectPreCommitDeps()...)
		case SourceTerraform:
			deps = append(deps, f.collectTerraformDeps()...)
		case SourceNpm:
			deps = append(deps, f.collectNpmDeps()...)
		case SourcePypi:
			deps = append(deps, f.collectPypiDeps()...)
		case SourceCargo:
			deps = append(deps, f.collectCargoDeps()...)
		case SourceGem:
			deps = append(deps, f.collectGemDeps()...)
		default:
			return fmt.Errorf("unknown audit source %q (valid: %s)", s, strings.Join(allSources, ", "))
		}
	}

	local := f.scanLocalRunInstalls()
	local = append(local, f.scanLocalMCP()...)
	if len(local) > 0 && f.Report == nil {
		fmt.Printf("local unpinned installs (%d):\n", len(local))
		for _, l := range local {
			fmt.Printf("  %s\n", l)
		}
		fmt.Println()
	}

	srcFindings := f.scanDependencySources()
	srcRisk := 0
	for _, s := range srcFindings {
		if s.Risk {
			srcRisk++
		}
	}
	if len(srcFindings) > 0 && f.Report == nil {
		fmt.Printf("dependency sources (%d):\n", len(srcFindings))
		for _, s := range srcFindings {
			fmt.Printf("  %s\n", s)
		}
		fmt.Println()
	}

	var results []auditResult
	seen := map[string]bool{}

	for _, d := range deps {
		if d.skip != "" {
			results = append(results, auditResult{source: d.source, label: d.label, skipped: d.skip})
			continue
		}
		if d.tfProvider {
			// A provider's repo hygiene is not audited here, only whether the
			// pinned version has a known advisory.
			checks := []checkResult{checkKnownAdvisory(d)}
			results = append(results, auditResult{
				source: d.source, label: d.label, repo: d.owner + "/" + d.repo,
				checks: checks, bucket: bucket(checks),
			})
			continue
		}
		key := d.owner + "/" + d.repo
		if seen[key] {
			continue
		}
		seen[key] = true

		files, err := fetchWorkflows(d.owner, d.repo, f.GitHubToken)
		if err != nil {
			log.Warn().Str("dep", d.label).Err(err).Msg("failed to fetch workflows")
			results = append(results, auditResult{source: d.source, label: d.label, repo: key, skipped: "fetch failed"})
			continue
		}

		res := auditResult{source: d.source, label: d.label, repo: key, scanned: len(files)}
		var agg refScan
		for name, body := range files {
			refs := findUnpinned(body)
			agg.total += refs.total
			agg.suppressed += refs.suppressed
			for _, u := range refs.unpinned {
				agg.unpinned = append(agg.unpinned, name+": "+u)
			}
			for _, u := range findRunInstalls(body) {
				agg.total++
				agg.unpinned = append(agg.unpinned, name+": "+u)
			}
		}
		res.total = agg.total
		res.suppressed = agg.suppressed
		res.unpinned = agg.unpinned
		res.checks = runChecks(d, files, agg, f.GitHubToken)
		res.bucket = bucket(res.checks)
		results = append(results, res)
	}

	var problems []error
	if f.Report != nil {
		f.Report.Audit = auditReport(results, local, srcFindings)
		if err := auditVerdict(results); err != nil {
			problems = append(problems, err)
		}
	} else if err := reportAudit(results); err != nil {
		problems = append(problems, err)
	}
	if len(local) > 0 {
		problems = append(problems, fmt.Errorf("%d local unpinned installs", len(local)))
	}
	if srcRisk > 0 {
		problems = append(problems, fmt.Errorf("%d dependency sources outside the allowed registries", srcRisk))
	}
	return errors.Join(problems...)
}

// goModule is a module a go.mod requires, with the version it requires.
type goModule struct {
	Path    string
	Version string
}

func (f *Flags) listModules() ([]goModule, error) {
	if f.Deep {
		cmd := exec.Command("go", "list", "-m", "-json", "all")
		cmd.Dir = f.Directory
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list -m all: %w", err)
		}
		dec := json.NewDecoder(strings.NewReader(string(out)))
		var mods []goModule
		for {
			var m struct {
				Path    string
				Version string
				Main    bool
			}
			if err := dec.Decode(&m); err != nil {
				if err == io.EOF {
					break
				}
				return nil, err
			}
			if !m.Main {
				mods = append(mods, goModule{m.Path, m.Version})
			}
		}
		return mods, nil
	}

	data, err := os.ReadFile(filepath.Join(f.Directory, "go.mod"))
	if err != nil {
		return nil, err
	}
	mf, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		return nil, err
	}
	var mods []goModule
	for _, r := range mf.Require {
		if !r.Indirect {
			mods = append(mods, goModule{r.Mod.Path, r.Mod.Version})
		}
	}
	return mods, nil
}

// goProxyURL is the Go module proxy used to resolve vanity import paths. A var
// so tests can point it at a local server.
var goProxyURL = "https://proxy.golang.org"

// maxProxyResponse bounds how much of a proxy response is read.
const maxProxyResponse = 1 << 20

// resolveRepo maps a Go module path to its GitHub owner and repo.
//
// Vanity paths are resolved through the Go module proxy rather than by
// fetching https://<module>?go-get=1, so scanning a go.mod never makes ghat
// connect to a host chosen by the scanned repository.
func resolveRepo(modulePath string) (owner, repo string, err error) {
	if rest, ok := strings.CutPrefix(modulePath, "github.com/"); ok {
		return splitGithubPath(rest)
	}

	if o, r, ok := gopkgInRepo(modulePath); ok {
		return o, r, nil
	}

	escaped, err := module.EscapePath(modulePath)
	if err != nil {
		return "", "", fmt.Errorf("invalid module path: %w", err)
	}

	client := &http.Client{Timeout: 15 * time.Second}

	resp, err := client.Get(goProxyURL + "/" + escaped + "/@latest")
	if err != nil {
		return "", "", fmt.Errorf("proxy lookup failed: %w", err)
	}

	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("proxy lookup failed: status %d", resp.StatusCode)
	}

	var info struct {
		Origin struct {
			URL string
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxProxyResponse)).Decode(&info); err != nil {
		return "", "", fmt.Errorf("proxy lookup failed: %w", err)
	}

	if info.Origin.URL == "" {
		return "", "", fmt.Errorf("proxy returned no origin for %s", modulePath)
	}

	repoURL := strings.TrimSuffix(info.Origin.URL, ".git")

	rest, ok := strings.CutPrefix(repoURL, "https://github.com/")
	if !ok {
		return "", "", fmt.Errorf("not on GitHub (%s)", repoURL)
	}

	return splitGithubPath(rest)
}

// gopkgInRepo maps gopkg.in paths to their GitHub repo without a network call:
// gopkg.in/pkg.v3 is github.com/go-pkg/pkg, gopkg.in/user/pkg.v3 is
// github.com/user/pkg.
func gopkgInRepo(modulePath string) (owner, repo string, ok bool) {
	rest, found := strings.CutPrefix(modulePath, "gopkg.in/")
	if !found {
		return "", "", false
	}

	parts := strings.Split(rest, "/")
	last := parts[len(parts)-1]

	idx := strings.LastIndex(last, ".v")
	if idx <= 0 {
		return "", "", false
	}

	name := last[:idx]

	switch len(parts) {
	case 1:
		return "go-" + name, name, true
	case 2:
		return parts[0], name, true
	default:
		return "", "", false
	}
}

func splitGithubPath(p string) (string, string, error) {
	parts := strings.Split(p, "/")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("malformed github path %q", p)
	}
	return parts[0], parts[1], nil
}

func fetchWorkflows(owner, repo, token string) (map[string][]byte, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/%s/contents/.github/workflows", owner, repo)
	listing, err := GetGithubBody(token, url)
	if err != nil {
		if strings.Contains(err.Error(), "status 404") {
			return map[string][]byte{}, nil
		}
		return nil, err
	}
	items, ok := listing.([]interface{})
	if !ok {
		return map[string][]byte{}, nil
	}

	out := map[string][]byte{}
	for _, it := range items {
		m, ok := it.(map[string]interface{})
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		typ, _ := m["type"].(string)
		itemURL, _ := m["url"].(string)
		if typ != "file" || (!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) {
			continue
		}
		file, err := GetGithubBody(token, itemURL)
		if err != nil {
			log.Warn().Str("file", name).Err(err).Msg("failed to fetch workflow file")
			continue
		}
		fm, ok := file.(map[string]interface{})
		if !ok {
			continue
		}
		enc, _ := fm["content"].(string)
		dec, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(enc, "\n", ""))
		if err != nil {
			continue
		}
		out[name] = dec
	}
	return out, nil
}

type refScan struct {
	total      int
	suppressed int
	unpinned   []string
}

func findUnpinned(body []byte) refScan {
	var rs refScan
	for _, line := range strings.Split(string(body), "\n") {
		m := usesRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ref := strings.TrimSpace(m[1])
		if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "docker://") {
			continue
		}
		at := strings.LastIndex(ref, "@")
		if at < 0 {
			continue
		}
		if isSuppressed(line) {
			rs.suppressed++
			continue
		}
		rs.total++
		if !shaRe.MatchString(ref[at+1:]) {
			rs.unpinned = append(rs.unpinned, ref)
		}
	}
	return rs
}

func reportAudit(results []auditResult) error {
	type tally struct{ ok, risk, stale, total int }
	bySource := map[string]*tally{}
	var risk, stale int

	for _, r := range results {
		if _, ok := bySource[r.source]; !ok {
			bySource[r.source] = &tally{}
		}
		if r.skipped != "" {
			fmt.Printf("[  ?? ] %-10s %-45s skipped: %s\n", r.source, r.label, r.skipped)
			continue
		}
		t := bySource[r.source]
		t.total++
		switch r.bucket {
		case "RISK":
			t.risk++
			risk++
		case "STALE":
			t.stale++
			stale++
		default:
			t.ok++
		}
		pass, total := score(r.checks)
		fmt.Printf("[%-5s] %-10s %-45s %-35s %d/%d\n", r.bucket, r.source, r.label, r.repo, pass, total)
		if r.bucket != "ok" {
			fmt.Printf("        %s\n", formatChecks(r.checks))
			for i, u := range r.unpinned {
				if i == 5 {
					fmt.Printf("          ... and %d more\n", len(r.unpinned)-5)
					break
				}
				fmt.Printf("          %s\n", u)
			}
		}
	}

	fmt.Printf("\n  %-10s %5s %5s %5s %5s\n", "", "total", "ok", "risk", "stale")
	for _, s := range allSources {
		if t, ok := bySource[s]; ok {
			fmt.Printf("  %-10s %5d %5d %5d %5d\n", s, t.total, t.ok, t.risk, t.stale)
		}
	}

	if risk > 0 {
		return fmt.Errorf("%d RISK, %d STALE", risk, stale)
	}
	if stale > 0 {
		fmt.Printf("\n%d STALE (no RISK findings)\n", stale)
	}
	return nil
}

func formatChecks(checks []checkResult) string {
	var b strings.Builder
	for i, c := range checks {
		if i > 0 {
			b.WriteString("  ")
		}
		switch c.outcome {
		case checkPass:
			b.WriteString("✓ ")
		case checkFail:
			b.WriteString("✗ ")
		case checkSkip:
			b.WriteString("- ")
		}
		b.WriteString(c.name)
		if c.detail != "" {
			b.WriteString(" (" + c.detail + ")")
		}
	}
	return b.String()
}

func (f *Flags) collectGoDeps() []dep {
	mods, err := f.listModules()
	if err != nil {
		log.Warn().Err(err).Msg("audit: no go.mod found, skipping go source")
		return nil
	}
	var deps []dep
	for _, m := range mods {
		owner, repo, err := resolveRepo(m.Path)
		if err != nil {
			deps = append(deps, dep{source: SourceGo, label: m.Path, skip: err.Error()})
			continue
		}
		deps = append(deps, dep{source: SourceGo, label: m.Path, owner: owner, repo: repo, version: m.Version})
	}
	return deps
}

func (f *Flags) collectGHADeps() []dep {
	seen := map[string]bool{}
	var deps []dep
	for _, file := range f.Entries {
		abs, _ := filepath.Abs(file)
		if !strings.Contains(filepath.ToSlash(abs), githubWorkflowPath) {
			continue
		}
		if ext := filepath.Ext(file); ext != yamlExtension && ext != yamlAltExtension {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(body), "\n") {
			m := usesRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if isSuppressed(line) {
				continue
			}
			ref := strings.TrimSpace(m[1])
			if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "docker://") {
				continue
			}
			path, ver, _ := strings.Cut(ref, "@")
			parts := strings.SplitN(path, "/", 3)
			if len(parts) < 2 {
				continue
			}
			key := parts[0] + "/" + parts[1]
			if seen[key] {
				continue
			}
			seen[key] = true
			d := dep{source: SourceGHA, label: key, owner: parts[0], repo: parts[1]}
			if shaRe.MatchString(ver) {
				d.pinnedSHA = ver
				d.pinnedTag = pinTagFromLine(line)
			}
			deps = append(deps, d)
		}
	}
	return deps
}

func (f *Flags) collectPreCommitDeps() []dep {
	data, err := os.ReadFile(filepath.Join(f.Directory, PreCommitConfigFile))
	if err != nil {
		return nil
	}
	var cfg ConfigFile
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		log.Warn().Err(err).Msg("audit: failed to parse .pre-commit-config.yaml")
		return nil
	}
	tags := preCommitPinTags(data)
	var deps []dep
	for _, r := range cfg.Repos {
		if !strings.Contains(r.Repo, "://") {
			continue
		}
		owner, repo, ok := githubOwnerRepo(r.Repo)
		if !ok {
			deps = append(deps, dep{source: SourcePreCommit, label: r.Repo, skip: "not on GitHub"})
			continue
		}
		d := dep{source: SourcePreCommit, label: r.Repo, owner: owner, repo: repo}
		if shaRe.MatchString(r.Rev) {
			d.pinnedSHA = r.Rev
			d.pinnedTag = tags[r.Rev]
		}
		deps = append(deps, d)
	}
	return deps
}

func (f *Flags) collectTerraformDeps() []dep {
	seen := map[string]bool{}
	locks := map[string]map[string]string{} // dir -> provider -> locked version
	var deps []dep
	for _, file := range f.Entries {
		if filepath.Ext(file) != ".tf" {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		hf, _ := hclwrite.ParseConfig(body, file, hcl.Pos{Line: 1, Column: 1})
		if hf == nil {
			continue
		}
		dir := filepath.Dir(file)
		locked, ok := locks[dir]
		if !ok {
			locked = lockedProviderVersions(filepath.Join(dir, ".terraform.lock.hcl"))
			locks[dir] = locked
		}
		for _, block := range hf.Body().Blocks() {
			switch block.Type() {
			case "module":
				src := GetStringValue(block, "source")
				owner, repo, ok := githubOwnerRepo(src)
				if !ok {
					continue
				}
				key := owner + "/" + repo
				if seen[key] {
					continue
				}
				seen[key] = true
				deps = append(deps, dep{source: SourceTerraform, label: src, owner: owner, repo: repo, ref: moduleSourceRef(src)})
			case "terraform":
				for _, inner := range block.Body().Blocks() {
					if inner.Type() != "required_providers" {
						continue
					}
					for name, attr := range inner.Body().Attributes() {
						p, err := parseProviderBlock(name, attr)
						if err != nil || p.Namespace == "" || p.Type == "" {
							continue
						}
						// The lock file records the version actually installed, so it
						// wins. Without it, only an exact pin names a version: a
						// constraint such as "~> 5.0" does not.
						cur := strings.TrimSpace(p.CurrentVersion)
						if v := locked[p.Namespace+"/"+p.Type]; v != "" {
							cur = v
						}
						if cur == "" || hasVersionConstraint(cur) {
							continue
						}
						key := "provider " + p.Namespace + "/" + p.Type + "@" + cur
						if seen[key] {
							continue
						}
						seen[key] = true
						deps = append(deps, dep{
							source: SourceTerraform, label: key, owner: p.Namespace,
							repo: "terraform-provider-" + p.Type, version: cur, tfProvider: true,
						})
					}
				}
			}
		}
	}
	return deps
}

// lockedProviderVersions reads a .terraform.lock.hcl and returns the version
// selected for each provider, keyed by "namespace/type". A missing or
// unparseable file gives an empty map.
func lockedProviderVersions(path string) map[string]string {
	out := map[string]string{}
	body, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	hf, _ := hclwrite.ParseConfig(body, path, hcl.Pos{Line: 1, Column: 1})
	if hf == nil {
		return out
	}
	for _, block := range hf.Body().Blocks() {
		if block.Type() != "provider" || len(block.Labels()) != 1 {
			continue
		}
		// The label is the full address: registry.terraform.io/hashicorp/aws.
		parts := strings.Split(block.Labels()[0], "/")
		if len(parts) < 2 {
			continue
		}
		if v := GetStringValue(block, "version"); v != "" {
			out[parts[len(parts)-2]+"/"+parts[len(parts)-1]] = v
		}
	}
	return out
}

// moduleSourceRef returns the ?ref= a git module source pins, or "".
func moduleSourceRef(src string) string {
	_, ref, ok := strings.Cut(src, "?ref=")
	if !ok {
		return ""
	}
	ref, _, _ = strings.Cut(ref, "&")
	return ref
}

func githubOwnerRepo(s string) (string, string, bool) {
	m := ghRepoRe.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	return m[1], strings.TrimSuffix(m[2], ".git"), true
}

// auditVerdict is reportAudit's exit decision without the printing.
func auditVerdict(results []auditResult) error {
	var risk, stale int
	for _, r := range results {
		switch {
		case r.skipped != "":
		case r.bucket == "RISK":
			risk++
		case r.bucket == "STALE":
			stale++
		}
	}
	if risk > 0 {
		return fmt.Errorf("%d RISK, %d STALE", risk, stale)
	}
	return nil
}

// auditReport converts audit results for --json.
func auditReport(results []auditResult, local []string, sources []sourceFinding) *AuditReport {
	out := &AuditReport{Dependencies: []AuditEntry{}, LocalInstalls: []string{}, Sources: []string{}}
	out.LocalInstalls = append(out.LocalInstalls, local...)
	for _, s := range sources {
		out.Sources = append(out.Sources, s.String())
	}
	outcome := map[checkOutcome]string{checkPass: "pass", checkFail: "fail", checkSkip: "skip"}
	for _, r := range results {
		e := AuditEntry{Source: r.source, Label: r.label, Repo: r.repo, Bucket: r.bucket, Skipped: r.skipped, Unpinned: r.unpinned}
		e.Pass, e.Total = score(r.checks)
		for _, c := range r.checks {
			e.Checks = append(e.Checks, AuditCheck{Name: c.name, Outcome: outcome[c.outcome], Detail: c.detail})
		}
		out.Dependencies = append(out.Dependencies, e)
	}
	return out
}
