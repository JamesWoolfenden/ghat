package core

import (
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file adds the structural workflow facts that AnalyzeWorkflow reports
// beyond pinning: which job a step is in and its with: inputs, docker://
// steps, whether a job pushes, publishes or passes artifacts, the triggers,
// GitHub's cache-mode setting, and tool-version inputs that float even when
// the action itself is pinned. The detection shares its definitions with
// harden (jobPushes, jobPublishes, isReleaseWorkflow, lowTrustTriggers) so the
// fixer and the analysis agree.

// DockerStepAnalysis describes a step that runs a container image directly
// (uses: docker://image). These are not in Steps: they have no ref to pin,
// only a digest.
type DockerStepAnalysis struct {
	// Job is the job key the step belongs to.
	Job string
	// Image is the reference after docker://, e.g. "alpine:3.20" or
	// "alpine@sha256:…".
	Image string
	// IsDigestPinned is true when Image carries an @sha256: digest.
	IsDigestPinned bool
	// Line is the 1-indexed source line of the uses: key.
	Line int
}

// stepFacts are the YAML-derived details for one uses: step, keyed by the
// line of its uses: value.
type stepFacts struct {
	job  string
	with map[string]string
}

// workflowFacts is the YAML pass behind the fields this file adds.
type workflowFacts struct {
	steps     map[int]stepFacts
	docker    []DockerStepAnalysis
	jobs      map[string]*jobFacts
	triggers  []string
	release   bool
	lowTrust  bool
	readAll   bool
	cacheMode string
	callOnly  bool
}

type jobFacts struct {
	needs     []string
	cacheMode string
	pushes    bool
	publishes bool
	uploads   bool
	downloads bool
	idToken   bool
}

func analyzeWorkflowFacts(content []byte) workflowFacts {
	f := workflowFacts{steps: map[int]stepFacts{}, jobs: map[string]*jobFacts{}}
	var root yaml.Node
	if err := yaml.Unmarshal(content, &root); err != nil || len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return f
	}
	top := root.Content[0]

	tr := workflowTriggers(top)
	for t := range tr {
		f.triggers = append(f.triggers, t)
	}
	sort.Strings(f.triggers)
	for _, t := range lowTrustTriggers {
		if _, ok := tr[t]; ok {
			f.lowTrust = true
		}
	}
	f.release = isReleaseWorkflow(top)
	_, call := tr["workflow_call"]
	f.callOnly = call && len(tr) == 1
	f.cacheMode = scalarOf(mapValue(top, "cache-mode"))
	if p := mapValue(top, "permissions"); p != nil && p.Kind == yaml.ScalarNode && p.Value == "read-all" {
		f.readAll = true
	}

	jobs := mapValue(top, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return f
	}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		name, job := jobs.Content[i].Value, jobs.Content[i+1]
		if job.Kind != yaml.MappingNode {
			continue
		}
		jf := &jobFacts{
			needs:     scalarList(mapValue(job, "needs")),
			cacheMode: scalarOf(mapValue(job, "cache-mode")),
		}
		if p := mapValue(job, "permissions"); p != nil && p.Kind == yaml.MappingNode {
			jf.idToken = scalarOf(mapValue(p, "id-token")) == "write"
		}
		steps := mapValue(job, "steps")
		if steps != nil && steps.Kind == yaml.SequenceNode {
			jf.pushes = jobPushes(steps)
			jf.publishes = jobPublishes(steps)
			for _, s := range steps.Content {
				u := mapValue(s, "uses")
				if u == nil || u.Kind != yaml.ScalarNode {
					continue
				}
				uses := strings.TrimSpace(u.Value)
				if img, ok := strings.CutPrefix(uses, "docker://"); ok {
					f.docker = append(f.docker, DockerStepAnalysis{
						Job: name, Image: img, IsDigestPinned: strings.Contains(img, "@sha256:"), Line: u.Line,
					})
					continue
				}
				switch strings.ToLower(strings.SplitN(uses, "@", 2)[0]) {
				case "actions/upload-artifact":
					jf.uploads = true
				case "actions/download-artifact":
					jf.downloads = true
				}
				f.steps[u.Line] = stepFacts{job: name, with: withInputs(mapValue(s, "with"))}
			}
		}
		f.jobs[name] = jf
	}
	return f
}

// releaseJobs works out which jobs build or ship a release: every job in a
// release or tag-push workflow, every job that publishes (or holds
// id-token: write, which exists to authenticate a publish or deploy), and,
// following the artifact chain, every job that uploads an artifact a release
// job further down its needs: chain downloads.
func (f workflowFacts) releaseJobs() map[string]bool {
	names := make([]string, 0, len(f.jobs))
	for n := range f.jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	rel := make(map[string]bool, len(names))
	for _, n := range names {
		j := f.jobs[n]
		rel[n] = f.release || j.publishes || j.idToken
	}
	for changed := true; changed; {
		changed = false
		for _, n := range names {
			if !rel[n] || !f.jobs[n].downloads {
				continue
			}
			for _, dep := range f.ancestors(n) {
				if j := f.jobs[dep]; j != nil && j.uploads && !rel[dep] {
					rel[dep] = true
					changed = true
				}
			}
		}
	}
	return rel
}

// ancestors returns every job reachable from start through needs:.
func (f workflowFacts) ancestors(start string) []string {
	seen := map[string]bool{start: true}
	var out []string
	var queue []string
	if j := f.jobs[start]; j != nil {
		queue = append(queue, j.needs...)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
		if j := f.jobs[n]; j != nil {
			queue = append(queue, j.needs...)
		}
	}
	return out
}

// effectiveCacheMode applies GitHub's override (job value over top-level).
// It returns the literal value, "default" when neither level sets one,
// "expression" for a ${{ }} value (GitHub documents only literals), or
// "inherited" for a workflow_call-only workflow that sets nothing, where the
// caller decides. determinable is false for the last two.
func (f workflowFacts) effectiveCacheMode(job string) (mode string, determinable bool) {
	m := f.cacheMode
	if j := f.jobs[job]; j != nil && j.cacheMode != "" {
		m = j.cacheMode
	}
	switch {
	case strings.Contains(m, "${{"):
		return "expression", false
	case m != "":
		return m, true
	case f.callOnly:
		return "inherited", false
	}
	return "default", true
}

// floatingToolRule describes a tool-version input on an action that installs
// a tool: the action can be SHA-pinned while the tool it downloads still
// moves.
type floatingToolRule struct {
	input string
	// absentFloats is true when leaving the input out installs a moving
	// version (the action's default is "latest" or a range).
	absentFloats bool
	// fileInput is an alternative input (e.g. version-file) that pins the
	// version when set.
	fileInput string
}

// floatingToolRules is keyed by lower-cased action name. Defaults are taken
// from each action's action.yml / source:
//   - goreleaser-action version defaults to "~> v2"
//   - setup-terraform terraform_version and setup-opentofu tofu_version
//     default to "latest"
//   - golangci-lint-action uses "latest" when version is empty
//   - zizmor-action version defaults to "latest"
//   - sbom-action / download-syft, trivy-action and cosign-installer default
//     to a fixed release, so only an explicit moving value floats
var floatingToolRules = map[string]floatingToolRule{
	"goreleaser/goreleaser-action":      {input: "version", absentFloats: true},
	"hashicorp/setup-terraform":         {input: "terraform_version", absentFloats: true},
	"zizmorcore/zizmor-action":          {input: "version", absentFloats: true},
	"opentofu/setup-opentofu":           {input: "tofu_version", absentFloats: true},
	"golangci/golangci-lint-action":     {input: "version", absentFloats: true, fileInput: "version-file"},
	"anchore/sbom-action":               {input: "syft-version"},
	"anchore/sbom-action/download-syft": {input: "syft-version"},
	"aquasecurity/trivy-action":         {input: "version"},
	"sigstore/cosign-installer":         {input: "cosign-release"},
	"actions/setup-go":                  {input: "go-version"},
	"actions/setup-node":                {input: "node-version"},
	"actions/setup-python":              {input: "python-version"},
}

// floatingInputs returns the tool-version inputs of a step that resolve to a
// moving version, as "input=value" ("input (unset)" when the default floats).
// An expression value can't be judged and is not reported.
func floatingInputs(action string, with map[string]string) []string {
	rule, ok := floatingToolRules[strings.ToLower(action)]
	if !ok {
		return nil
	}
	v, set := with[rule.input]
	if !set || strings.TrimSpace(v) == "" {
		if rule.absentFloats && (rule.fileInput == "" || with[rule.fileInput] == "") {
			return []string{rule.input + " (unset)"}
		}
		return nil
	}
	if isFloatingVersion(v) {
		return []string{rule.input + "=" + v}
	}
	return nil
}

// isFloatingVersion reports whether a version input names a moving target: a
// channel keyword, an lts/ alias, a range or comparison, or an x / * wildcard
// segment. An exact major.minor (e.g. "1.22") is not counted: it follows
// patch releases by design.
func isFloatingVersion(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || strings.Contains(v, "${{") {
		return false
	}
	switch v {
	case "latest", "stable", "oldstable", "current", "node", "nightly":
		return true
	}
	if strings.HasPrefix(v, "lts/") || strings.ContainsAny(v[:1], "~^<>*") {
		return true
	}
	for _, seg := range strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' }) {
		if seg == "x" || seg == "*" {
			return true
		}
	}
	return false
}

func scalarOf(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func scalarList(n *yaml.Node) []string {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return []string{n.Value}
	case yaml.SequenceNode:
		var out []string
		for _, c := range n.Content {
			if c.Kind == yaml.ScalarNode {
				out = append(out, c.Value)
			}
		}
		return out
	}
	return nil
}

// withInputs flattens a step's with: mapping to strings (scalars as written).
func withInputs(n *yaml.Node) map[string]string {
	if n == nil || n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		return nil
	}
	out := make(map[string]string, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		if v := n.Content[i+1]; v.Kind == yaml.ScalarNode {
			out[n.Content[i].Value] = v.Value
		}
	}
	return out
}
