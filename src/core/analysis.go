package core

import (
	"bytes"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// WorkflowAnalysis is the result of static-only analysis of a single GitHub
// Actions workflow file. No network calls are made; results depend only on the
// file content supplied.
type WorkflowAnalysis struct {
	// HasPermissions is true when the workflow declares a top-level
	// permissions: block (any value, including write-all).
	HasPermissions bool
	// IsWriteAll is true when permissions: write-all is set, granting the
	// GITHUB_TOKEN full repository write access to every job.
	IsWriteAll bool
	// HasDangerousTrigger is true when a dangerous trigger combination is
	// detected:
	//   - pull_request_target with a checkout of the PR head, OR
	//   - github.event.* interpolated directly into a run: shell block.
	HasDangerousTrigger  bool
	DangerousTriggerDesc string
	// HasConcurrency is true when the workflow declares a top-level
	// concurrency: block, preventing parallel runs from corrupting state.
	HasConcurrency bool
	// Line numbers (1-indexed) for the constructs above. 0 when absent.
	PermissionsLine      int
	WriteAllLine         int
	DangerousTriggerLine int
	// JobsLine is the line of the top-level `jobs:` key, used by editors
	// as an insert anchor for a permissions: block.
	JobsLine int
	// Steps is the ordered list of external uses: action references found in
	// the workflow. Local paths, docker:// refs, and reusable workflow calls
	// are excluded.
	Steps []StepAnalysis
	// Jobs is the per-job analysis, sorted by job name.
	Jobs []JobAnalysis
	// RunSteps is the ordered list of inline run: shell-script steps found in
	// the workflow, one entry per step across all jobs. Steps with no run:
	// key (uses: steps) are excluded — see StepAnalysis for those.
	RunSteps []RunStepAnalysis
	// DockerSteps lists the uses: docker://image steps, which Steps leaves
	// out because they pin by digest, not by ref.
	DockerSteps []DockerStepAnalysis
	// IsReadAll is true when the top-level permissions: is read-all.
	IsReadAll bool
	// Triggers is the sorted list of on: event names.
	Triggers []string
	// IsReleaseWorkflow is true for a workflow triggered by release or by a
	// tag push.
	IsReleaseWorkflow bool
	// HasLowTrustTrigger is true when a trigger runs in a context an outsider
	// can influence (pull_request_target, issue_comment, issues,
	// workflow_run, discussion, discussion_comment).
	HasLowTrustTrigger bool
	// CacheMode is the literal top-level cache-mode: value, "" when unset.
	CacheMode string
	// Name is the top-level name: of the workflow, "" when unset. A
	// workflow_run trigger refers to its source workflows by this name.
	Name string
	// IssueCommentTypes is the on.issue_comment.types list as written. Empty
	// when no types are declared, in which case GitHub runs the workflow for
	// created, edited and deleted comments.
	IssueCommentTypes []string
	// WorkflowRunWorkflows is the on.workflow_run.workflows list: the names
	// of the workflows whose completion triggers this one.
	WorkflowRunWorkflows []string
	// ArtifactSteps lists every actions/upload-artifact and
	// actions/download-artifact step, so a repo-level pass can join an
	// uploading workflow to the workflow_run workflow that downloads it.
	ArtifactSteps []ArtifactStepAnalysis
}

// StepAnalysis describes a single external uses: step.
type StepAnalysis struct {
	// Action is the action reference without the @ref part, e.g.
	// "actions/checkout" or "aws-actions/configure-aws-credentials".
	Action string
	// Ref is the raw ref as written in the YAML, e.g. "v4" or the ghat
	// pinned format "abc1234…  # v4".
	Ref string
	// IsSHAPinned is true when Ref is anchored to an immutable 40-char
	// commit SHA (bare or in the "sha # tag" comment format).
	IsSHAPinned bool
	// SHA is the extracted commit SHA when IsSHAPinned is true.
	SHA string
	// Tag is the human-readable tag associated with SHA (from the
	// "sha # tag" comment), or the raw floating tag when not yet pinned.
	Tag string
	// IsShortSHA is true when Ref is an abbreviated (7-39 char) commit SHA.
	// Short prefixes are cheap to collide, so this is not an immutable pin.
	IsShortSHA bool
	// MissingTagComment is true when the step is SHA-pinned but carries no
	// "# tag" comment, so a reviewer cannot check what the SHA represents.
	// Informational only.
	MissingTagComment bool
	// Suppressed is true when the uses: line carries a # ghat:suppress
	// annotation — the step is intentionally exempt from pinning.
	Suppressed bool
	// ExposesSecretInEnv is true when the step's env: block contains a
	// ${{ secrets.* }} expression, leaking secret values into the process
	// environment where they are visible to child processes and debug logs.
	ExposesSecretInEnv bool
	// Job is the job key the step belongs to. "" when the step could not
	// be placed (e.g. the file is not valid YAML).
	Job string
	// With holds the step's with: inputs (scalar values as written).
	With map[string]string
	// FloatingInputs lists tool-version inputs that install a moving
	// version even though the action itself may be pinned, e.g.
	// "version=latest" or "terraform_version (unset)".
	FloatingInputs []string
	// Line is the 1-indexed source line of the `uses:` key. 0 when unknown.
	Line int
	// ID is the step's id:, "" when unset.
	ID string
	// If is the step's if: condition.
	If Condition
	// ReadsUntrusted is true when the step's with: values or env: reference
	// an attacker-controllable context (github.event.*, github.head_ref,
	// and inputs.* where a commenter or caller can supply them).
	ReadsUntrusted bool
	// WritesOutput is true when the step sets a step output, e.g. a
	// github-script step whose script calls setOutput.
	WritesOutput bool
	// OutputRefs lists the steps.<id>.outputs.<name> and
	// needs.<job>.outputs.<name> expressions the step interpolates in its
	// with: values or env:.
	OutputRefs []string
	// ScriptOutputRefs is the subset of OutputRefs written into an
	// actions/github-script step's script:, where the expanded value runs as
	// JavaScript. A reference passed through env: is not in it.
	ScriptOutputRefs []string
	// ScriptUntrusted is the first attacker-controllable expression
	// (github.event.*, github.head_ref, ...) written directly into an
	// actions/github-script script:, "" when there is none.
	ScriptUntrusted string
	// ChecksOutPRHead is true for an actions/checkout step whose ref: or
	// repository: points at the pull request head or merge ref (or a
	// workflow_run head), i.e. at code an outsider controls.
	ChecksOutPRHead bool
}

// RunStepAnalysis describes a single inline run: shell-script step, as
// opposed to an external uses: step (see StepAnalysis). Consumers can
// pattern-match Run against known-risky shell constructs (e.g. an unverified
// curl/wget download) and use Job to correlate steps within the same job
// (e.g. "a download step with no nearby checksum-verification step").
type RunStepAnalysis struct {
	// Job is the job key this step belongs to, e.g. "build".
	Job string
	// Run is the raw script content of the step's run: block, exactly as
	// written in the YAML (may be multi-line).
	Run string
	// Line is the 1-indexed source line of the `run:` key.
	Line int
	// ID is the step's id:, "" when unset.
	ID string
	// If is the step's if: condition.
	If Condition
	// ReadsUntrusted is true when the script or the step's env: values
	// reference an attacker-controllable context (github.event.*,
	// github.head_ref, and inputs.* where a commenter or caller can supply
	// them). A script that reads the value through an env var counts.
	ReadsUntrusted bool
	// WritesOutput is true when the script writes to $GITHUB_OUTPUT.
	WritesOutput bool
	// OutputRefs lists the steps.<id>.outputs.<name> and
	// needs.<job>.outputs.<name> expressions the step interpolates in its
	// script or env:.
	OutputRefs []string
	// ScriptOutputRefs is the subset of OutputRefs written into the run:
	// script itself, where the shell sees the expanded value. A reference
	// passed through env: is not in it.
	ScriptOutputRefs []string
	// ChecksOutPRHead is true when the script fetches or checks out the pull
	// request's code itself (gh pr checkout, or git fetch of a pull/... ref).
	ChecksOutPRHead bool
	// AfterPRHeadCheckout is true when an earlier step in the same job
	// checks out the pull request head (see StepAnalysis.ChecksOutPRHead),
	// so this script runs next to code an outsider controls.
	AfterPRHeadCheckout bool
}

// JobAnalysis describes a single job in the workflow.
type JobAnalysis struct {
	// Name is the job key in the YAML, e.g. "build" or "deploy".
	Name string
	// HasTimeout is true when timeout-minutes: is declared on the job.
	HasTimeout     bool
	TimeoutMinutes int
	// IsReusable is true when the job delegates entirely to a reusable
	// workflow via a job-level `uses:` key.  GitHub does not support
	// timeout-minutes on such jobs; the timeout lives inside the called
	// workflow.
	IsReusable bool
	// RunsOn is the normalised runner label(s) for the job. For a single
	// string label this is just that string; for a list of labels the
	// values are joined with commas.
	RunsOn string
	// HasPermissions is true when the job declares its own permissions: block.
	HasPermissions bool
	// Permissions maps each GitHub Actions permission scope to its value
	// (e.g. "contents" → "read").  When permissions: write-all is set the
	// map has a single "_all" key with value "write-all".
	Permissions map[string]string
	// Needs lists the jobs named in needs:.
	Needs []string
	// Pushes is true when a step pushes to the repository or opens a PR
	// with the checkout's token (git push/commit/tag, gh pr/release
	// create/upload, or a known push action).
	Pushes bool
	// Publishes is true when a step publishes to a registry or a release.
	Publishes bool
	// UploadsArtifact / DownloadsArtifact report actions/upload-artifact
	// and actions/download-artifact steps.
	UploadsArtifact   bool
	DownloadsArtifact bool
	// IsReleaseJob is true when the job builds or ships a release: any job
	// in a release workflow, a job that publishes or holds id-token: write,
	// or a job whose uploaded artifact a release job downstream downloads.
	IsReleaseJob bool
	// CacheMode is the literal job-level cache-mode: value, "" when unset.
	CacheMode string
	// EffectiveCacheMode is the cache-mode GitHub applies to the job: the
	// job value, else the top-level value, else "default" (GitHub picks
	// read or write by trigger). It is "expression" for a ${{ }} value and
	// "inherited" for a workflow_call-only workflow that sets nothing;
	// CacheModeDeterminable is false for those two.
	EffectiveCacheMode    string
	CacheModeDeterminable bool
	// Line is the 1-indexed source line of the job key. 0 when unknown.
	Line int
	// If is the job's if: condition.
	If Condition
	// Outputs lists the job's outputs: mappings, sorted by name, with the
	// step outputs each one is built from.
	Outputs []JobOutput
	// Secrets lists the secret names the job references anywhere (env,
	// with, run, if, container and services credentials), sorted, plus
	// "inherit" for a reusable-workflow call with secrets: inherit.
	// GITHUB_TOKEN is not listed; permissions: governs it.
	Secrets []string
	// LocalActionAfterPRHeadCheckout is true when a local action
	// (uses: ./...) runs after a step that checks out the pull request head,
	// so the job runs action code the pull request supplies.
	LocalActionAfterPRHeadCheckout bool
}

var (
	shaOnlyRe     = regexp.MustCompile(`^[0-9a-f]{40}`)
	concurrencyRe = regexp.MustCompile(`(?m)^concurrency:`)
)

// offsetToLine returns the 1-indexed line number containing byte offset off.
func offsetToLine(content []byte, off int) int {
	if off > len(content) {
		off = len(content)
	}
	return bytes.Count(content[:off], []byte{'\n'}) + 1
}

// matchLine returns the 1-indexed line of the first match of re in content,
// or 0 if there is no match. Leading newlines inside the match (from a `\s*`
// prefix) are skipped so the reported line is where the matched text sits.
func matchLine(re *regexp.Regexp, content []byte) int {
	loc := re.FindIndex(content)
	if loc == nil {
		return 0
	}
	off := loc[0]
	for off < loc[1] && (content[off] == '\n' || content[off] == '\r') {
		off++
	}
	return offsetToLine(content, off)
}

// ResolveActionSHA resolves action@tag to its commit SHA via the GitHub API,
// dereferencing annotated tag objects. action is "owner/repo" (or
// "owner/repo/subdir" — the subdir is stripped). Exported for the LSP server's
// pin-to-SHA code action.
func ResolveActionSHA(action, tag, token string) (string, error) {
	return resolveTagSHA(action, tag, token)
}

// ResolveImageDigest resolves a container image reference to a pinned form by
// performing a registry HEAD via go-containerregistry (keychain auth, with a
// ghcr.io override when githubToken is set). When dockerfileStyle is true the
// result is `image:tag@sha256:…` (valid FROM syntax); otherwise it is
// `image@sha256:… # tag` (YAML comment form used by GitLab CI / Kubernetes).
func ResolveImageDigest(image string, dockerfileStyle bool, githubToken string) (string, error) {
	ref := parseImageReference(image)
	// Library callers resolve exactly the reference they pass: never upgrade it.
	f := &Flags{GitHubToken: githubToken, PinOnly: true}
	digest, err := f.getImageDigest(&ref)
	if err != nil {
		return "", err
	}
	if dockerfileStyle {
		return formatDockerImage(ref, digest), nil
	}
	return formatImageWithDigest(ref, digest), nil
}

// IsSHAPinnedRef reports whether a raw ref value is pinned to an immutable
// commit SHA. It accepts both a bare 40-char hex SHA and the "sha # tag"
// comment format that ghat writes when pinning.
func IsSHAPinnedRef(ref string) bool {
	return shaOnlyRe.MatchString(strings.TrimSpace(ref))
}

// usesExtractRe matches any uses: line regardless of leading indentation or
// list-item dashes, capturing everything after the colon.
var usesExtractRe = regexp.MustCompile(`(?m)^\s*-?\s*uses:\s*(.+)`)

// AnalyzeWorkflow performs static analysis on the content of a GitHub Actions
// workflow file. filename is used only for descriptive fields in the result;
// no I/O is performed and no network calls are made.
//
// The function reuses the regexes and helpers already present in this package
// (permsRe, writeAllRe, prTargetRe, checkoutPRRe, runInjectRe, parsePinnedRef,
// parseSuppression) so the analysis stays in sync with ghat's own checks.
func AnalyzeWorkflow(filename string, content []byte) WorkflowAnalysis {
	var a WorkflowAnalysis

	// Permissions checks — regex on raw bytes avoids YAML parse overhead and
	// is identical to what ensurePermissions / checkPermissions already do.
	a.PermissionsLine = matchLine(permsRe, content)
	a.HasPermissions = a.PermissionsLine > 0
	a.WriteAllLine = matchLine(writeAllRe, content)
	a.IsWriteAll = a.WriteAllLine > 0

	// Concurrency check — top-level concurrency: block prevents parallel runs.
	a.HasConcurrency = concurrencyRe.Match(content)

	// Dangerous trigger detection — same logic as checkDangerousTrigger.
	if prTargetRe.Match(content) {
		if loc := checkoutPRRe.FindIndex(content); loc != nil {
			a.HasDangerousTrigger = true
			a.DangerousTriggerDesc = filename + ": pull_request_target with PR head checkout"
			a.DangerousTriggerLine = offsetToLine(content, loc[0])
		}
	}
	if !a.HasDangerousTrigger {
		if line, expr, found := findRunInjection(content); found {
			a.HasDangerousTrigger = true
			a.DangerousTriggerDesc = filename + ": ${{ " + expr + " }} interpolated into run:"
			a.DangerousTriggerLine = line
		}
	}

	a.JobsLine = matchLine(jobsRe, content)
	a.Steps = analyzeSteps(content)
	a.Jobs = analyzeJobs(content)
	a.RunSteps = analyzeRunSteps(content)

	f := analyzeWorkflowFacts(content)
	a.DockerSteps = f.docker
	a.IsReadAll = f.readAll
	a.Triggers = f.triggers
	a.IsReleaseWorkflow = f.release
	a.HasLowTrustTrigger = f.lowTrust
	a.CacheMode = f.cacheMode
	a.applyExploitFacts(content)

	// The pull_request_target checkout check above only matches ref:
	// ${{ github.event.pull_request... }} within a few lines of the checkout.
	// ChecksOutPRHead also covers github.head_ref, refs/pull/..., a fork
	// repository:, gh pr checkout and git fetch of a pull/ ref, and Triggers
	// sees the scalar and list forms (on: pull_request_target) that the
	// "pull_request_target:" regex misses.
	if !a.HasDangerousTrigger && slices.Contains(a.Triggers, "pull_request_target") {
		line := 0
		for _, st := range a.Steps {
			if st.ChecksOutPRHead && (line == 0 || st.Line < line) {
				line = st.Line
			}
		}
		for _, r := range a.RunSteps {
			if r.ChecksOutPRHead && (line == 0 || r.Line < line) {
				line = r.Line
			}
		}
		if line > 0 {
			a.HasDangerousTrigger = true
			a.DangerousTriggerDesc = filename + ": pull_request_target with PR head checkout"
			a.DangerousTriggerLine = line
		}
	}
	for i := range a.Steps {
		sf, ok := f.steps[a.Steps[i].Line]
		if !ok {
			continue
		}
		a.Steps[i].Job = sf.job
		a.Steps[i].With = sf.with
		a.Steps[i].FloatingInputs = floatingInputs(a.Steps[i].Action, sf.with)
	}
	release := f.releaseJobs()
	for i := range a.Jobs {
		name := a.Jobs[i].Name
		if jf := f.jobs[name]; jf != nil {
			a.Jobs[i].Needs = jf.needs
			a.Jobs[i].Pushes = jf.pushes
			a.Jobs[i].Publishes = jf.publishes
			a.Jobs[i].UploadsArtifact = jf.uploads
			a.Jobs[i].DownloadsArtifact = jf.downloads
			a.Jobs[i].CacheMode = jf.cacheMode
		}
		a.Jobs[i].IsReleaseJob = release[name]
		a.Jobs[i].EffectiveCacheMode, a.Jobs[i].CacheModeDeterminable = f.effectiveCacheMode(name)
	}

	return a
}

// analyzeSteps extracts every external uses: reference from the workflow
// content, classifying each one for SHA pinning status and suppression.
// It also performs a YAML-based pass to detect steps that expose secrets
// in their env: block.
func analyzeSteps(content []byte) []StepAnalysis {
	// Build a set of action names whose steps expose secrets in env:
	secretEnvActions := buildSecretEnvActions(content)

	var steps []StepAnalysis

	for _, idx := range usesExtractRe.FindAllSubmatchIndex(content, -1) {
		line := string(content[idx[0]:idx[1]])
		rawValue := strings.TrimSpace(string(content[idx[2]:idx[3]]))
		lineNo := offsetToLine(content, idx[0])

		suppressed, _ := parseSuppression(line)

		// Strip YAML string quoting ("uses: \"owner/action@tag\"").
		if len(rawValue) > 1 {
			if q := rawValue[0]; q == '"' || q == '\'' {
				rawValue = rawValue[1:]
				if len(rawValue) > 0 && rawValue[len(rawValue)-1] == q {
					rawValue = rawValue[:len(rawValue)-1]
				}
			}
		}

		parts := strings.SplitN(rawValue, "@", 2)
		action := strings.TrimSpace(parts[0])

		// Skip local/composite action paths, docker:// refs, and reusable
		// workflow calls — these have no version registry to pin against.
		if strings.HasPrefix(action, ".") ||
			strings.HasPrefix(action, "/") ||
			strings.HasPrefix(action, "docker://") ||
			strings.Contains(action, "/.github/workflows/") {
			continue
		}

		step := StepAnalysis{
			Action:             action,
			Suppressed:         suppressed,
			ExposesSecretInEnv: secretEnvActions[action],
			Line:               lineNo,
		}

		if len(parts) > 1 {
			ref := strings.TrimSpace(parts[1])
			// Skip dynamic expressions — they cannot be statically analysed.
			if strings.HasPrefix(ref, "$") {
				continue
			}
			step.Ref = ref
			step.IsSHAPinned = IsSHAPinnedRef(ref)
			if sha, tag := parsePinnedRef(ref); sha != "" {
				// Pinned in "sha # tag" format.
				step.SHA = sha
				step.Tag = tag
			} else if step.IsSHAPinned {
				// Bare SHA with no tag comment.
				step.SHA = strings.Fields(ref)[0]
			} else {
				// Floating tag or branch ref.
				step.Tag = ref
				step.IsShortSHA = isShortSHA(ref)
			}
			step.MissingTagComment = step.IsSHAPinned && step.Tag == ""
		}

		steps = append(steps, step)
	}

	return steps
}

// buildSecretEnvActions returns a set of action names whose steps have an
// env: block containing a ${{ secrets.* }} expression in the given workflow.
// This is used by analyzeSteps to annotate StepAnalysis.ExposesSecretInEnv.
// When the same action appears multiple times, the flag is conservative: if
// any instance exposes secrets in env, all instances are flagged.
func buildSecretEnvActions(content []byte) map[string]bool {
	var wf workflowFull
	if err := yaml.Unmarshal(content, &wf); err != nil {
		return nil
	}
	result := make(map[string]bool)
	for _, job := range wf.Jobs {
		for _, step := range job.Steps {
			if step.Uses == "" {
				continue
			}
			if stepEnvExposesSecrets(step.Env) {
				parts := strings.SplitN(step.Uses, "@", 2)
				action := strings.TrimSpace(parts[0])
				result[action] = true
			}
		}
	}
	return result
}

// stepEnvExposesSecrets reports whether any value in the step's env: map
// contains a ${{ secrets.* }} expression.
func stepEnvExposesSecrets(env map[string]interface{}) bool {
	for _, v := range env {
		if s, ok := v.(string); ok && strings.Contains(s, "${{ secrets.") {
			return true
		}
	}
	return false
}

// workflowFull is a comprehensive YAML struct for extracting per-job fields
// including steps, permissions, and runner labels.
type workflowFull struct {
	Jobs map[string]workflowJobFull `yaml:"jobs"`
}

type workflowJobFull struct {
	TimeoutMinutes *int               `yaml:"timeout-minutes"`
	Uses           string             `yaml:"uses"`
	RunsOn         interface{}        `yaml:"runs-on"`
	Permissions    interface{}        `yaml:"permissions"`
	Steps          []workflowStepFull `yaml:"steps"`
}

type workflowStepFull struct {
	Uses string                 `yaml:"uses"`
	Env  map[string]interface{} `yaml:"env"`
}

// analyzeJobs parses the workflow YAML and returns per-job metadata sorted by
// job name for deterministic output. Each job carries the source line of its
// key for editor diagnostics.
func analyzeJobs(content []byte) []JobAnalysis {
	var root yaml.Node
	if err := yaml.Unmarshal(content, &root); err != nil {
		return nil
	}
	jobsNode := findMappingValue(&root, "jobs")
	if jobsNode == nil || jobsNode.Kind != yaml.MappingNode {
		return nil
	}

	jobs := make([]JobAnalysis, 0, len(jobsNode.Content)/2)
	for i := 0; i+1 < len(jobsNode.Content); i += 2 {
		key, val := jobsNode.Content[i], jobsNode.Content[i+1]
		var job workflowJobFull
		_ = val.Decode(&job)

		j := JobAnalysis{
			Name:       key.Value,
			Line:       key.Line,
			IsReusable: job.Uses != "",
			RunsOn:     normalizeRunsOn(job.RunsOn),
		}
		if job.TimeoutMinutes != nil {
			j.HasTimeout = true
			j.TimeoutMinutes = *job.TimeoutMinutes
		}
		j.HasPermissions, j.Permissions = parseJobPermissions(job.Permissions)
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(i, k int) bool { return jobs[i].Name < jobs[k].Name })
	return jobs
}

// analyzeRunSteps parses the workflow YAML and returns every inline run:
// step across all jobs, in document order within each job. Reusable-workflow
// jobs (job-level uses:, no steps:) contribute nothing.
func analyzeRunSteps(content []byte) []RunStepAnalysis {
	var root yaml.Node
	if err := yaml.Unmarshal(content, &root); err != nil {
		return nil
	}
	jobsNode := findMappingValue(&root, "jobs")
	if jobsNode == nil || jobsNode.Kind != yaml.MappingNode {
		return nil
	}

	var out []RunStepAnalysis
	for i := 0; i+1 < len(jobsNode.Content); i += 2 {
		jobName := jobsNode.Content[i].Value
		stepsNode := findMappingValue(jobsNode.Content[i+1], "steps")
		if stepsNode == nil || stepsNode.Kind != yaml.SequenceNode {
			continue
		}
		for _, stepNode := range stepsNode.Content {
			if stepNode.Kind != yaml.MappingNode {
				continue
			}
			runNode := findMappingValue(stepNode, "run")
			if runNode == nil || runNode.Value == "" {
				continue
			}
			out = append(out, RunStepAnalysis{
				Job:  jobName,
				Run:  runNode.Value,
				Line: runNode.Line,
			})
		}
	}
	return out
}

// findMappingValue returns the value node for key at the document's top-level
// mapping, or nil. It tolerates a DocumentNode wrapper.
func findMappingValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// normalizeRunsOn converts the runs-on YAML value (string or list) to a
// canonical string. Lists are joined with commas.
func normalizeRunsOn(v interface{}) string {
	switch x := v.(type) {
	case string:
		return x
	case []interface{}:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ",")
	}
	return ""
}

// parseJobPermissions extracts HasPermissions and the permissions map from
// the raw YAML value of a job's permissions: field. The field can be:
//   - absent / nil  → (false, nil)
//   - a string       → (true, {"_all": value}) — e.g. "write-all"
//   - a mapping      → (true, {scope: value, …})
func parseJobPermissions(v interface{}) (bool, map[string]string) {
	if v == nil {
		return false, nil
	}
	switch x := v.(type) {
	case string:
		if x != "" {
			return true, map[string]string{"_all": x}
		}
	case map[string]interface{}:
		perms := make(map[string]string, len(x))
		for k, val := range x {
			if s, ok := val.(string); ok {
				perms[k] = s
			}
		}
		if len(perms) > 0 {
			return true, perms
		}
	}
	return false, nil
}
