package core

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"
)

// HardenResult describes what HardenWorkflow did to a workflow.
type HardenResult struct {
	Fixes   []string // changes made
	Reports []string // findings left for a human to decide
}

var (
	// pushesRe finds steps that need the checkout's credentials afterwards.
	pushesRe = regexp.MustCompile(`\bgit\s+(?:push|commit|tag)\b|\bgh\s+(?:pr|release)\s+(?:create|upload)\b`)
	// pushActions are actions that push or open PRs with the checkout's token.
	pushActions = []string{"create-pull-request", "git-auto-commit", "add-and-commit", "github-push-action"}
	// lowTrustTriggers run with a token or in a context an outsider can influence.
	lowTrustTriggers = []string{"pull_request_target", "issue_comment", "issues", "workflow_run", "discussion", "discussion_comment"}
)

type insertion struct {
	after   int // 1-based line to insert after (0 = before line 1)
	text    []string
	replace bool // replace line `after` with text instead of inserting after it
}

// HardenWorkflow applies the mechanical, low-risk workflow hardening fixes and
// reports the ones that need a decision. It edits text rather than
// re-serialising, so comments and layout survive.
func HardenWorkflow(content []byte) ([]byte, HardenResult, error) {
	var res HardenResult
	var root yaml.Node
	if err := yaml.Unmarshal(content, &root); err != nil {
		return content, res, fmt.Errorf("not valid YAML: %w", err)
	}
	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return content, res, nil
	}
	top := root.Content[0]

	eol := "\n"
	if bytes.Contains(content, []byte("\r\n")) {
		eol = "\r\n"
	}

	triggers := workflowTriggers(top)
	var ins []insertion

	// persist-credentials: false on checkout, unless the job pushes.
	if jobs := mapValue(top, "jobs"); jobs != nil && jobs.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			jobName := jobs.Content[i].Value
			steps := mapValue(jobs.Content[i+1], "steps")
			if steps == nil || steps.Kind != yaml.SequenceNode {
				continue
			}
			pushes := jobPushes(steps)
			for _, step := range steps.Content {
				uses := mapValue(step, "uses")
				if uses == nil || !isCheckout(uses.Value) {
					continue
				}
				with := mapValue(step, "with")
				if with != nil && mapValue(with, "persist-credentials") != nil {
					continue
				}
				if pushes {
					res.Reports = append(res.Reports, fmt.Sprintf("job %q: checkout keeps credentials because the job pushes or opens a PR (line %d)", jobName, uses.Line))
					continue
				}
				useKey := mapKeyNode(step, "uses")
				col := useKey.Column
				switch {
				case with == nil:
					ins = append(ins, insertion{after: uses.Line, text: []string{
						strings.Repeat(" ", col-1) + "with:",
						strings.Repeat(" ", col-1+2) + "persist-credentials: false",
					}})
				case with.Kind == yaml.MappingNode && len(with.Content) > 0:
					first := with.Content[0]
					ins = append(ins, insertion{after: mapKeyNode(step, "with").Line, text: []string{
						strings.Repeat(" ", first.Column-1) + "persist-credentials: false",
					}})
				default:
					res.Reports = append(res.Reports, fmt.Sprintf("job %q: cannot add persist-credentials to the flow-style with: on line %d", jobName, uses.Line))
					continue
				}
				res.Fixes = append(res.Fixes, fmt.Sprintf("job %q: set persist-credentials: false on checkout (line %d)", jobName, uses.Line))
			}
		}
	}

	// cache-mode: none for workflows that publish releases.
	cm := mapValue(top, "cache-mode")
	if isReleaseWorkflow(top) && cm == nil {
		if jobsKey := mapKeyNode(top, "jobs"); jobsKey != nil {
			ins = append(ins, insertion{after: jobsKey.Line - 1, text: []string{"cache-mode: none", ""}})
			res.Fixes = append(res.Fixes, "set top-level cache-mode: none (release workflow)")
		}
	}

	// Per-action cache switches on release workflows: a fallback for GHES and
	// for linters that do not understand cache-mode yet.
	if isReleaseWorkflow(top) {
		if jobs := mapValue(top, "jobs"); jobs != nil && jobs.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(jobs.Content); i += 2 {
				jobName := jobs.Content[i].Value
				steps := mapValue(jobs.Content[i+1], "steps")
				if steps == nil || steps.Kind != yaml.SequenceNode {
					continue
				}
				for _, step := range steps.Content {
					fixes, reports, more := releaseCacheFixes(step, jobName)
					res.Fixes = append(res.Fixes, fixes...)
					res.Reports = append(res.Reports, reports...)
					ins = append(ins, more...)
				}
			}
		}
	}

	// A workflow that publishes on workflow_dispatch is not a release workflow, so it
	// got no cache protection. Its publishing jobs get a literal job-level
	// cache-mode: none (documented, and it overrides any workflow-level value).
	// Never an expression: GitHub does not document whether one is accepted.
	if _, dispatch := workflowTriggers(top)["workflow_dispatch"]; dispatch && !isReleaseWorkflow(top) {
		if jobs := mapValue(top, "jobs"); jobs != nil && jobs.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(jobs.Content); i += 2 {
				jobName, job := jobs.Content[i].Value, jobs.Content[i+1]
				if job.Kind != yaml.MappingNode || mapValue(job, "cache-mode") != nil {
					continue
				}
				steps := mapValue(job, "steps")
				if steps == nil || steps.Kind != yaml.SequenceNode || !jobPublishes(steps) {
					continue
				}
				if job.Style&yaml.FlowStyle != 0 || len(job.Content) == 0 {
					res.Reports = append(res.Reports, fmt.Sprintf("job %q publishes on workflow_dispatch but is written in flow style; add cache-mode: none by hand (line %d)", jobName, jobs.Content[i].Line))
					continue
				}
				ins = append(ins, insertion{after: jobs.Content[i].Line, text: []string{
					strings.Repeat(" ", job.Content[0].Column-1) + "cache-mode: none",
				}})
				res.Fixes = append(res.Fixes, fmt.Sprintf("job %q: set cache-mode: none (publishes on workflow_dispatch)", jobName))
			}
		}
	}

	// permissions: read-all -> contents: read, when no job needs more.
	if p := mapValue(top, "permissions"); p != nil && p.Kind == yaml.ScalarNode && p.Value == "read-all" && p.Tag == "!!str" && p.Style == 0 {
		if why := needsMoreThanContentsRead(top); why != "" {
			res.Reports = append(res.Reports, fmt.Sprintf("permissions: read-all (line %d) not narrowed, consider contents: read plus the scopes each job needs: %s", p.Line, why))
		} else if rep, ok := narrowReadAll(content, p.Line, eol); ok {
			ins = append(ins, insertion{after: p.Line, text: rep, replace: true})
			res.Fixes = append(res.Fixes, fmt.Sprintf("narrowed permissions: read-all to contents: read (line %d)", p.Line))
		}
	}

	// Report-only findings.
	for _, t := range lowTrustTriggers {
		if _, ok := triggers[t]; !ok {
			continue
		}
		if cm != nil && (cm.Value == "write" || cm.Value == "write-only") {
			res.Reports = append(res.Reports, fmt.Sprintf("cache-mode: %s on a %s workflow lets untrusted runs poison the cache", cm.Value, t))
		}
	}
	return applyInsertions(content, ins, eol), res, nil
}

func applyInsertions(content []byte, ins []insertion, eol string) []byte {
	if len(ins) == 0 {
		return content
	}
	lines := strings.SplitAfter(string(content), "\n")
	sort.SliceStable(ins, func(i, j int) bool { return ins[i].after > ins[j].after })
	for _, in := range ins {
		var add []string
		for _, l := range in.text {
			add = append(add, l+eol)
		}
		at := in.after
		if at > len(lines) {
			at = len(lines)
		}
		if in.replace {
			if at > 0 {
				lines[at-1] = strings.Join(add, "")
			}
			continue
		}
		// A final line with no newline needs one before anything follows it.
		if at > 0 && !strings.HasSuffix(lines[at-1], "\n") {
			lines[at-1] += eol
		}
		lines = append(lines[:at], append(add, lines[at:]...)...)
	}
	return []byte(strings.Join(lines, ""))
}

var (
	readAllLineRe = regexp.MustCompile(`^(\s*)permissions:[ \t]*read-all([ \t]*#[^\r\n]*)?\r?\n?$`)
	// tokenUseRe finds steps that call the API with the workflow token, which
	// may need read scopes beyond contents.
	tokenUseRe = regexp.MustCompile(`(?i)github[._]token|\bgh\s|\bgh$|api\.github\.com|\bcurl\b[^\n]*github`)
	// contentsOnlyActions use at most the repository contents (or the runner's
	// own artifact/cache credentials), never other GITHUB_TOKEN scopes.
	contentsOnlyActions = []string{
		"actions/checkout@", "actions/setup-go@", "actions/setup-node@", "actions/setup-python@",
		"actions/setup-java@", "actions/setup-dotnet@", "actions/cache@",
		"actions/upload-artifact@", "actions/download-artifact@",
	}
)

// narrowReadAll rewrites the single `permissions: read-all` line (1-based line
// number) to a contents: read block, keeping indentation and any comment.
func narrowReadAll(content []byte, line int, eol string) ([]string, bool) {
	lines := strings.SplitAfter(string(content), "\n")
	if line < 1 || line > len(lines) {
		return nil, false
	}
	m := readAllLineRe.FindStringSubmatch(lines[line-1])
	if m == nil {
		return nil, false
	}
	return []string{m[1] + "permissions:" + m[2], m[1] + "  contents: read"}, true
}

// needsMoreThanContentsRead explains why a workflow cannot be narrowed to
// contents: read, or returns "" when every job without its own permissions:
// block only uses actions known to need contents access.
func needsMoreThanContentsRead(top *yaml.Node) string {
	jobs := mapValue(top, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return "no jobs found"
	}
	inherited := 0
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		name, job := jobs.Content[i].Value, jobs.Content[i+1]
		if mapValue(job, "permissions") != nil {
			continue // the job sets its own scopes; read-all does not apply
		}
		inherited++
		if mapValue(job, "uses") != nil {
			return fmt.Sprintf("job %q calls a reusable workflow", name)
		}
		steps := mapValue(job, "steps")
		if steps == nil || steps.Kind != yaml.SequenceNode {
			return fmt.Sprintf("job %q has no steps to inspect", name)
		}
		for _, step := range steps.Content {
			if u := mapValue(step, "uses"); u != nil {
				known := false
				for _, a := range contentsOnlyActions {
					if strings.HasPrefix(strings.ToLower(u.Value), a) {
						known = true
						break
					}
				}
				if !known {
					return fmt.Sprintf("job %q uses %s, whose token needs are unknown", name, u.Value)
				}
			}
			if scalarMatches(step, tokenUseRe) {
				return fmt.Sprintf("job %q uses the workflow token or the gh CLI", name)
			}
		}
	}
	if inherited == 0 {
		return "every job already sets its own permissions"
	}
	return ""
}

// scalarMatches reports whether any scalar under n matches re.
func scalarMatches(n *yaml.Node, re *regexp.Regexp) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.ScalarNode {
		return re.MatchString(n.Value)
	}
	for _, c := range n.Content {
		if scalarMatches(c, re) {
			return true
		}
	}
	return false
}

// releaseCacheFixes turns off the dependency cache of a setup-* action in a
// release workflow, so a poisoned cache cannot reach the published artifact.
//   - setup-go: cache defaults to on, so set cache: false.
//   - setup-node: set package-manager-cache: false (newer versions cache
//     automatically); an explicit cache: is reported, not removed.
//   - setup-python, setup-java: cache is opt-in, so an explicit cache: is
//     reported rather than rewritten to a value those actions do not accept.
func releaseCacheFixes(step *yaml.Node, jobName string) (fixes, reports []string, ins []insertion) {
	uses := mapValue(step, "uses")
	if uses == nil {
		return
	}
	action := strings.ToLower(uses.Value)
	with := mapValue(step, "with")
	switch {
	case strings.HasPrefix(action, "actions/setup-go@"):
		if c := mapValue(with, "cache"); c != nil {
			if c.Kind != yaml.ScalarNode || c.Value == "false" {
				return
			}
			key := mapKeyNode(with, "cache")
			ins = append(ins, insertion{after: key.Line, replace: true, text: []string{strings.Repeat(" ", key.Column-1) + "cache: false"}})
			fixes = append(fixes, fmt.Sprintf("job %q: set cache: false on setup-go (line %d)", jobName, key.Line))
			return
		}
		if add, ok := withKeyInsertion(step, with, "cache: false"); ok {
			ins = append(ins, add)
			fixes = append(fixes, fmt.Sprintf("job %q: set cache: false on setup-go (line %d)", jobName, uses.Line))
		} else {
			reports = append(reports, fmt.Sprintf("job %q: cannot add cache: false to the flow-style with: on line %d", jobName, uses.Line))
		}
	case strings.HasPrefix(action, "actions/setup-node@"):
		if mapValue(with, "package-manager-cache") == nil {
			if add, ok := withKeyInsertion(step, with, "package-manager-cache: false"); ok {
				ins = append(ins, add)
				fixes = append(fixes, fmt.Sprintf("job %q: set package-manager-cache: false on setup-node (line %d)", jobName, uses.Line))
			} else {
				reports = append(reports, fmt.Sprintf("job %q: cannot add package-manager-cache to the flow-style with: on line %d", jobName, uses.Line))
			}
		}
		if c := mapValue(with, "cache"); c != nil {
			reports = append(reports, fmt.Sprintf("job %q: setup-node cache: %s on a release workflow (line %d): consider removing it", jobName, c.Value, c.Line))
		}
	case strings.HasPrefix(action, "actions/setup-python@"), strings.HasPrefix(action, "actions/setup-java@"):
		if c := mapValue(with, "cache"); c != nil {
			reports = append(reports, fmt.Sprintf("job %q: %s cache: %s on a release workflow (line %d): consider removing it", jobName, strings.SplitN(action, "@", 2)[0], c.Value, c.Line))
		}
	}
	return
}

// withKeyInsertion adds `entry` (a "key: value" line) to a step's with: block,
// creating the block when the step has none. It reports false for a flow-style
// with: it cannot edit line by line.
func withKeyInsertion(step, with *yaml.Node, entry string) (insertion, bool) {
	uses := mapKeyNode(step, "uses")
	switch {
	case with == nil:
		col := uses.Column
		return insertion{after: mapValue(step, "uses").Line, text: []string{
			strings.Repeat(" ", col-1) + "with:",
			strings.Repeat(" ", col-1+2) + entry,
		}}, true
	case with.Kind == yaml.MappingNode && len(with.Content) > 0:
		return insertion{after: mapKeyNode(step, "with").Line, text: []string{
			strings.Repeat(" ", with.Content[0].Column-1) + entry,
		}}, true
	}
	return insertion{}, false
}

func isCheckout(uses string) bool {
	return strings.HasPrefix(strings.ToLower(uses), "actions/checkout@")
}

func jobPushes(steps *yaml.Node) bool {
	for _, s := range steps.Content {
		if run := mapValue(s, "run"); run != nil && pushesRe.MatchString(run.Value) {
			return true
		}
		if u := mapValue(s, "uses"); u != nil {
			for _, a := range pushActions {
				if strings.Contains(u.Value, a) {
					return true
				}
			}
		}
	}
	return false
}

// workflowTriggers returns the on: triggers as a set; the value is the
// trigger's config node, or nil.
func workflowTriggers(top *yaml.Node) map[string]*yaml.Node {
	out := map[string]*yaml.Node{}
	on := mapValue(top, "on")
	if on == nil {
		return out
	}
	switch on.Kind {
	case yaml.ScalarNode:
		out[on.Value] = nil
	case yaml.SequenceNode:
		for _, n := range on.Content {
			out[n.Value] = nil
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(on.Content); i += 2 {
			out[on.Content[i].Value] = on.Content[i+1]
		}
	}
	return out
}

var (
	// publishRunRe matches shell commands that publish to a registry or a release.
	publishRunRe = regexp.MustCompile(`(?m)\b(?:(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?publish|vsce\s+publish|ovsx\s+publish|twine\s+upload|cargo\s+publish|gem\s+push|docker\s+push|dotnet\s+nuget\s+push|poetry\s+publish|uv\s+publish|flit\s+publish|helm\s+push|goreleaser\s+release|gh\s+release\s+(?:create|upload))\b`)
	// publishActions are actions whose purpose is publishing.
	publishActions = []string{
		"pypa/gh-action-pypi-publish@", "goreleaser/goreleaser-action@", "softprops/action-gh-release@",
		"ncipollo/release-action@", "JS-DevTools/npm-publish@", "actions/create-release@",
		"actions/upload-release-asset@", "svenstaro/upload-release-action@",
	}
)

// jobPublishes reports whether any step publishes an artifact: a known publish
// command, a publishing action, or docker/build-push-action with push: true.
func jobPublishes(steps *yaml.Node) bool {
	for _, s := range steps.Content {
		if run := mapValue(s, "run"); run != nil && publishRunRe.MatchString(run.Value) {
			return true
		}
		u := mapValue(s, "uses")
		if u == nil {
			continue
		}
		for _, a := range publishActions {
			if strings.Contains(u.Value, a) {
				return true
			}
		}
		if strings.Contains(u.Value, "docker/build-push-action@") {
			if push := mapValue(mapValue(s, "with"), "push"); push != nil && push.Value == "true" {
				return true
			}
		}
	}
	return false
}

// isReleaseWorkflow: triggered by a release or a tag push.
func isReleaseWorkflow(top *yaml.Node) bool {
	tr := workflowTriggers(top)
	if _, ok := tr["release"]; ok {
		return true
	}
	if push, ok := tr["push"]; ok && push != nil {
		return mapValue(push, "tags") != nil
	}
	return false
}

func mapKeyNode(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i]
		}
	}
	return nil
}

func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// Harden applies HardenWorkflow to every workflow file in scope. With --dry-run
// it prints the diff and writes nothing.
func (f *Flags) Harden() error {
	for _, file := range f.GetGHA() {
		if base := filepath.Base(file); base == "action.yml" || base == "action.yaml" {
			continue // composite actions have no workflow-level settings to harden
		}
		if vendoredPath(file) {
			continue // third-party workflows are not ours to edit
		}
		buffer, err := os.ReadFile(file)
		if err != nil {
			return &ghaFileError{file}
		}
		out, res, err := HardenWorkflow(buffer)
		if err != nil {
			log.Warn().Err(err).Str("file", file).Msg("skipping workflow that does not parse")
			continue
		}
		for _, fix := range res.Fixes {
			log.Info().Str("file", file).Msg(fix)
		}
		for _, rep := range res.Reports {
			log.Warn().Str("file", file).Msg("needs a decision: " + rep)
		}
		if string(out) == string(buffer) {
			continue
		}
		f.printDiff(file, string(buffer), string(out))
		if !f.DryRun {
			if err := safeWriteFile(file, out, 0644); err != nil {
				return &writeGHAError{file}
			}
		}
	}
	return nil
}

// vendoredPath reports whether path is inside a dependency directory.
func vendoredPath(path string) bool {
	p := "/" + strings.ReplaceAll(filepath.ToSlash(path), `\`, "/") + "/"
	for _, d := range []string{"/node_modules/", "/vendor/", "/.terraform/"} {
		if strings.Contains(p, d) {
			return true
		}
	}
	return false
}

// pinDockerAction pins a `uses: docker://image:tag` step to the image's digest,
// keeping the tag as a trailing comment. It returns the rewritten source and
// whether anything changed. Quoted, already-pinned, suppressed and trusted-
// registry refs are left alone.
func (f *Flags) pinDockerAction(source, usesLine, rawValue string) (string, bool) {
	if ok, _ := parseSuppression(usesLine); ok || rawValue == "" || rawValue[0] == '"' || rawValue[0] == '\'' {
		return source, false
	}
	fields := strings.Fields(rawValue)
	img := fields[0]
	if !strings.HasPrefix(img, "docker://") || strings.Contains(img, "@") {
		return source, false
	}
	image := strings.TrimPrefix(img, "docker://")
	if f.IsTrustedRegistry(image) {
		return source, false
	}

	ref := parseImageReference(image)
	digest, err := imageDigestFunc(f, &ref)
	if err != nil {
		log.Warn().Err(err).Str("image", img).Msg("failed to get digest for docker:// ref, skipping")
		return source, false
	}

	base := image
	if i := strings.LastIndex(base, ":"); i > strings.LastIndex(base, "/") {
		base = base[:i]
	}
	pinned := "docker://" + base + "@" + digest
	if ref.Tag != "" {
		pinned += " # " + ref.Tag
	}

	re := regexp.MustCompile(`(?m)(uses:\s*)` + regexp.QuoteMeta(img) + `(?:[ \t]+#[^\r\n]*)?([ \t]*\r?)$`)
	out := re.ReplaceAllString(source, "${1}"+strings.ReplaceAll(pinned, "$", "$$")+"${2}")
	return out, out != source
}
