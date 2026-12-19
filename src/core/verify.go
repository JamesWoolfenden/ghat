package core

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

// Check ids reported in PinFinding.Check.
const (
	CheckUnpinned      = "unpinned"
	CheckShortSHA      = "short-sha"
	CheckNoTagComment  = "no-tag-comment"
	CheckMovedTag      = "moved-tag"
	CheckTagMissing    = "tag-missing"
	CheckNotUpstream   = "not-upstream"
	CheckTooFresh      = "too-fresh"
	CheckKnownAdvisory = "known-advisory"
	CheckLookupFailed  = "lookup-failed"
)

// Severities reported in PinFinding.Severity, most severe first.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
	SeverityNote    = "note"
)

// PinChecks describes every check id, for reports and SARIF rule metadata.
var PinChecks = map[string]string{
	CheckUnpinned:      "Reference is not pinned to an immutable commit SHA or image digest",
	CheckShortSHA:      "Reference uses an abbreviated commit SHA, which is cheap to collide",
	CheckNoTagComment:  "SHA pin has no tag comment, so a reviewer cannot tell what it is or detect a moved tag",
	CheckMovedTag:      "The tag in the pin's comment now resolves to a different commit or digest than the pin",
	CheckTagMissing:    "The tag in the pin's comment no longer exists upstream",
	CheckNotUpstream:   "Pinned commit is not in the upstream repository's history (fork-only or missing)",
	CheckTooFresh:      "Pinned commit is newer than the --stable cooldown",
	CheckKnownAdvisory: "Pinned version has a known security advisory (OSV)",
	CheckLookupFailed:  "An online check could not complete",
}

// Kinds reported in PinFinding.Kind.
const (
	KindAction = "action"
	KindHook   = "hook"
	KindImage  = "image"
	KindModule = "module"
	KindHelm   = "helm"
)

// PinFinding is one problem with one pinned (or unpinned) reference.
type PinFinding struct {
	File        string `json:"file"`
	Line        int    `json:"line,omitempty"`
	Kind        string `json:"kind"`
	Ref         string `json:"ref"`
	Tag         string `json:"tag,omitempty"`
	PinnedSHA   string `json:"pinned,omitempty"`
	ResolvedSHA string `json:"resolved,omitempty"`
	Check       string `json:"check"`
	Severity    string `json:"severity"`
	Detail      string `json:"detail,omitempty"`
}

// VerifyOptions controls VerifyPins.
type VerifyOptions struct {
	GitHubToken string
	// Online enables the checks that need the network: moved tags, missing
	// tags, imposter commits, cooldown and advisories. When false only static
	// checks run and no request is made.
	Online bool
	// Stable is the cooldown in days for the too-fresh check; 0 turns it off.
	Stable uint
	// TrustedRegistries are image registry prefixes that need no pinning.
	TrustedRegistries []string
	// HelmLockRoot is the directory holding .ghat/helm.lock.yml. Empty turns
	// the moved-helm-chart check off.
	HelmLockRoot string
}

// Verifier runs VerifyPins over many files, sharing online lookups between
// them. It is safe for concurrent use.
type Verifier struct {
	opts VerifyOptions
	mu   *sync.Mutex
	memo map[string][]PinFinding
	helm *helmLockState
}

// helmLockState is the lock read once per run and shared by derived Verifiers.
type helmLockState struct {
	once sync.Once
	lock *HelmLock
	warn []PinFinding // the unreadable-lock warning, until it is reported
	mu   sync.Mutex
	idx  map[string]*helmVerifyIndex
}

// helmVerifyIndex is one repository's index fetch, done once per run.
type helmVerifyIndex struct {
	once sync.Once
	idx  *helmIndex
	err  error
}

// helmIndexFor fetches a repository's index once per run, memoising failure too.
func (v *Verifier) helmIndexFor(repository string) (*helmIndex, error) {
	st := v.helm
	key := normalizeHelmRepo(repository)
	st.mu.Lock()
	if st.idx == nil {
		st.idx = map[string]*helmVerifyIndex{}
	}
	r, ok := st.idx[key]
	if !ok {
		r = &helmVerifyIndex{}
		st.idx[key] = r
	}
	st.mu.Unlock()
	r.once.Do(func() { r.idx, r.err = helmIndexFetch(repository) })
	return r.idx, r.err
}

// NewVerifier returns a Verifier for opts.
func NewVerifier(opts VerifyOptions) *Verifier {
	return &Verifier{opts: opts, mu: &sync.Mutex{}, memo: map[string][]PinFinding{}, helm: &helmLockState{}}
}

// withTrusted returns a Verifier that shares v's lookups but trusts the given
// image registries (a repository's own .ghat.yml).
func (v *Verifier) withTrusted(trusted []string) *Verifier {
	if len(trusted) == 0 {
		return v
	}
	opts := v.opts
	opts.TrustedRegistries = append(append([]string(nil), opts.TrustedRegistries...), trusted...)
	return &Verifier{opts: opts, mu: v.mu, memo: v.memo, helm: v.helm}
}

// VerifyPins checks every pinned reference in one file: GitHub workflows and
// composite actions, pre-commit configs, Dockerfiles, GitLab CI, Kubernetes
// manifests, Compose files and Terraform modules. Other files give no
// findings. A failed online lookup is a note, never an error.
func VerifyPins(filename string, content []byte, opts VerifyOptions) []PinFinding {
	return NewVerifier(opts).Verify(filename, content)
}

// Verify is VerifyPins using v's shared lookups.
func (v *Verifier) Verify(filename string, content []byte) []PinFinding {
	var out []PinFinding
	switch {
	case isWorkflowFile(filename):
		out = append(out, v.verifyWorkflow(filename, content)...)
	case filepath.Base(filename) == PreCommitConfigFile:
		out = append(out, v.verifyPreCommit(filename, content)...)
	case isDockerfile(filename):
		out = append(out, v.verifyDockerfile(filename, content)...)
	case gitlabCIFileRe.MatchString(filename):
		out = append(out, v.verifyGitlab(filename, content)...)
	case isComposeFile(filename):
		if imgs, err := extractImages(string(content)); err == nil {
			out = append(out, v.verifyYAMLImages(filename, content, imgs)...)
		}
	case isYAML(filename) && hasKubeResource(string(content)):
		if imgs, err := extractKubeImages(string(content)); err == nil {
			out = append(out, v.verifyYAMLImages(filename, content, imgs)...)
		}
	case strings.HasSuffix(filename, ".tf") || strings.HasSuffix(filename, ".tofu"):
		out = append(out, verifyTerraform(filename, content)...)
	}
	if v.opts.Online && v.opts.HelmLockRoot != "" && helmCandidatePath(filename) && IsHelmFile(filename, content) {
		out = append(out, v.verifyHelm(filename, content)...)
	}
	SortFindings(out)
	return out
}

// SortFindings orders findings by file, line, then check id.
func SortFindings(fs []PinFinding) {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].File != fs[j].File {
			return fs[i].File < fs[j].File
		}
		if fs[i].Line != fs[j].Line {
			return fs[i].Line < fs[j].Line
		}
		return fs[i].Check < fs[j].Check
	})
}

// SeverityRank orders severities: error 3, warning 2, note 1, unknown 0.
func SeverityRank(s string) int {
	switch s {
	case SeverityError:
		return 3
	case SeverityWarning:
		return 2
	case SeverityNote:
		return 1
	}
	return 0
}

func isYAML(file string) bool {
	return strings.HasSuffix(file, ".yml") || strings.HasSuffix(file, ".yaml")
}

// isWorkflowFile matches GitHub workflow files and composite action metadata.
func isWorkflowFile(file string) bool {
	if !isYAML(file) {
		return false
	}
	if strings.Contains(filepath.ToSlash(file), githubWorkflowPath) {
		return true
	}
	base := filepath.Base(file)
	return base == "action.yml" || base == "action.yaml"
}

func (v *Verifier) verifyWorkflow(file string, content []byte) []PinFinding {
	var out []PinFinding
	for _, s := range AnalyzeWorkflow(file, content).Steps {
		if s.Suppressed {
			continue
		}
		base := PinFinding{File: file, Line: s.Line, Kind: KindAction, Ref: s.Action, Tag: s.Tag, PinnedSHA: s.SHA}
		switch {
		case s.Ref == "":
			out = append(out, with(base, CheckUnpinned, SeverityError, "no @ref: runs the default branch"))
			continue
		case s.IsShortSHA:
			out = append(out, with(base, CheckShortSHA, SeverityError, "abbreviated SHA "+s.Ref))
			continue
		case !s.IsSHAPinned:
			out = append(out, with(base, CheckUnpinned, SeverityError, "pinned to "+s.Ref+", which can be moved"))
			continue
		case s.MissingTagComment:
			out = append(out, with(base, CheckNoTagComment, SeverityWarning, "add a # tag comment (ghat swot writes one)"))
		}
		if v.opts.Online {
			parts := ownerRepoParts(s.Action)
			if parts[0] == "" || parts[1] == "" {
				continue
			}
			out = append(out, v.onlineCommit(base, dep{source: SourceGHA, owner: parts[0], repo: parts[1], pinnedSHA: s.SHA, pinnedTag: s.Tag})...)
		}
	}
	imgs, err := extractGHAContainerImages(string(content))
	if err == nil {
		out = append(out, v.verifyYAMLImages(file, content, imgs)...)
	}
	return out
}

func (v *Verifier) verifyPreCommit(file string, content []byte) []PinFinding {
	var out []PinFinding
	tags := preCommitPinTags(content)
	for _, r := range AnalyzePreCommit(content).Repos {
		if r.Suppressed {
			continue
		}
		sha := strings.Fields(r.Rev + " ")[0]
		base := PinFinding{File: file, Line: r.Line, Kind: KindHook, Ref: r.Repo, Tag: tags[sha]}
		if !r.IsSHAPinned {
			out = append(out, with(base, CheckUnpinned, SeverityError, "rev "+r.Rev+" can be moved"))
			continue
		}
		base.PinnedSHA = sha
		if base.Tag == "" {
			out = append(out, with(base, CheckNoTagComment, SeverityWarning, "add a # tag comment (ghat sift writes one)"))
		}
		if v.opts.Online {
			owner, repo, ok := githubOwnerRepo(r.Repo)
			if !ok {
				continue
			}
			out = append(out, v.onlineCommit(base, dep{source: SourcePreCommit, owner: owner, repo: repo, pinnedSHA: sha, pinnedTag: base.Tag})...)
		}
	}
	return out
}

func (v *Verifier) verifyDockerfile(file string, content []byte) []PinFinding {
	var out []PinFinding
	for _, img := range AnalyzeDockerfileWithTrusted(content, v.opts.TrustedRegistries).Images {
		if img.Suppressed || img.Trusted || strings.EqualFold(img.Image, "scratch") || strings.Contains(img.Resolved, "$") {
			continue
		}
		base := PinFinding{File: file, Line: img.Line, Kind: KindImage, Ref: img.Resolved, Tag: img.Tag}
		if !img.IsDigestPinned {
			out = append(out, with(base, CheckUnpinned, SeverityError, "image has no @sha256 digest"))
			continue
		}
		if v.opts.Online {
			out = append(out, v.onlineImage(base, img.Resolved, "")...)
		}
	}
	return out
}

func (v *Verifier) verifyGitlab(file string, content []byte) []PinFinding {
	var imgs []string
	for _, j := range AnalyzeGitlabCI(content).Jobs {
		for _, img := range j.Images {
			imgs = append(imgs, strings.TrimSpace(strings.SplitN(img.Name, "#", 2)[0]))
		}
	}
	return v.verifyYAMLImages(file, content, imgs)
}

// verifyYAMLImages checks image references written in YAML (GitLab CI,
// Kubernetes, Compose, workflow container/services), where a digest pin may
// carry its tag in a trailing comment.
func (v *Verifier) verifyYAMLImages(file string, content []byte, imgs []string) []PinFinding {
	var out []PinFinding
	text := string(content)
	seen := map[string]bool{}
	for _, img := range imgs {
		img = strings.Trim(strings.TrimSpace(img), `"'`)
		if img == "" || seen[img] || strings.Contains(img, "$") || isTrustedRegistry(img, v.opts.TrustedRegistries) {
			continue
		}
		seen[img] = true
		if ok, _ := imageLineSuppression(text, img); ok {
			continue
		}
		ref := parseImageReference(img)
		base := PinFinding{File: file, Line: lineOf(text, img), Kind: KindImage, Ref: img, Tag: ref.Tag}
		if ref.Digest == "" {
			out = append(out, with(base, CheckUnpinned, SeverityError, "image has no @sha256 digest"))
			continue
		}
		comment := commentTagFor(text, img)
		if ref.Tag == "" && comment == "" {
			out = append(out, with(base, CheckNoTagComment, SeverityNote, "digest pin with no tag: nothing to check it against"))
			continue
		}
		if v.opts.Online {
			out = append(out, v.onlineImage(base, img, comment)...)
		}
	}
	return out
}

func isTrustedRegistry(img string, trusted []string) bool {
	for _, t := range trusted {
		if t != "" && strings.HasPrefix(img, t) {
			return true
		}
	}
	return false
}

// lineOf returns the 1-indexed line of the first occurrence of needle, or 0.
func lineOf(text, needle string) int {
	i := strings.Index(text, needle)
	if i < 0 {
		return 0
	}
	return strings.Count(text[:i], "\n") + 1
}

func with(base PinFinding, check, severity, detail string) PinFinding {
	base.Check, base.Severity, base.Detail = check, severity, detail
	return base
}

// onlineCommit runs the network checks for a commit-pinned action or hook.
// Results are memoised per repo, commit and tag.
func (v *Verifier) onlineCommit(base PinFinding, d dep) []PinFinding {
	key := strings.Join([]string{base.Kind, d.owner, d.repo, d.pinnedSHA, d.pinnedTag}, "|")
	v.mu.Lock()
	cached, ok := v.memo[key]
	v.mu.Unlock()
	if !ok {
		cached = v.commitChecks(d)
		v.mu.Lock()
		v.memo[key] = cached
		v.mu.Unlock()
	}
	out := make([]PinFinding, 0, len(cached))
	for _, c := range cached {
		f := base
		f.Check, f.Severity, f.Detail, f.ResolvedSHA = c.Check, c.Severity, c.Detail, c.ResolvedSHA
		out = append(out, f)
	}
	return out
}

func (v *Verifier) commitChecks(d dep) []PinFinding {
	var out []PinFinding
	tok := v.opts.GitHubToken
	repo := d.owner + "/" + d.repo
	tagMatches := false

	if d.pinnedTag != "" {
		got, matches, err := tagMatchesPin(repo, d.pinnedTag, d.pinnedSHA, tok)
		switch {
		case err != nil && isNotFound(err):
			out = append(out, PinFinding{Check: CheckTagMissing, Severity: SeverityError,
				Detail: fmt.Sprintf("tag %s not found in %s", d.pinnedTag, repo)})
		case err != nil:
			out = append(out, PinFinding{Check: CheckLookupFailed, Severity: SeverityNote,
				Detail: fmt.Sprintf("resolving %s@%s: %v", repo, d.pinnedTag, err)})
		case !matches:
			out = append(out, PinFinding{Check: CheckMovedTag, Severity: SeverityError, ResolvedSHA: got,
				Detail: fmt.Sprintf("tag %s now resolves to %s, pinned %s: the tag was moved, or the comment never matched the pin",
					d.pinnedTag, shortSHA(got), shortSHA(d.pinnedSHA))})
		default:
			tagMatches = true
		}
	}

	if !tagMatches {
		res := verifyPin(dep{owner: d.owner, repo: d.repo, pinnedSHA: d.pinnedSHA}, tok)
		switch res.outcome {
		case checkFail:
			out = append(out, PinFinding{Check: CheckNotUpstream, Severity: SeverityError, Detail: res.detail})
		case checkSkip:
			if res.detail == "lookup failed" {
				out = append(out, PinFinding{Check: CheckLookupFailed, Severity: SeverityNote,
					Detail: "checking " + repo + " history: " + res.detail})
			}
		}
	}

	if v.opts.Stable > 0 {
		when, err := commitDate(repo, d.pinnedSHA, tok)
		switch {
		case err != nil:
			out = append(out, PinFinding{Check: CheckLookupFailed, Severity: SeverityNote,
				Detail: "commit date for cooldown: " + err.Error()})
		case time.Since(when) < time.Duration(v.opts.Stable)*24*time.Hour:
			out = append(out, PinFinding{Check: CheckTooFresh, Severity: SeverityWarning,
				Detail: fmt.Sprintf("committed %s, inside the %d-day cooldown", when.Format("2006-01-02"), v.opts.Stable)})
		}
	}

	if res := checkKnownAdvisory(d); res.outcome == checkFail {
		out = append(out, PinFinding{Check: CheckKnownAdvisory, Severity: SeverityError, Detail: res.detail})
	}
	return out
}

// onlineImage checks that a digest-pinned image's tag still resolves to the
// pinned digest. comment is the tag from a trailing "# tag" comment, if any.
func (v *Verifier) onlineImage(base PinFinding, img, comment string) []PinFinding {
	ref := parseImageReference(img)
	tag := ref.Tag
	if tag == "" {
		tag = comment
	}
	if tag == "" || ref.Digest == "" {
		return nil
	}
	key := "image|" + ref.Registry + "/" + ref.Repository + ":" + tag + "@" + ref.Digest

	v.mu.Lock()
	cached, ok := v.memo[key]
	v.mu.Unlock()
	if !ok {
		probe := ImageReference{Registry: ref.Registry, Repository: ref.Repository, Tag: tag, Original: img}
		got, err := imageDigestFunc(&Flags{GitHubToken: v.opts.GitHubToken, PinOnly: true}, &probe)
		switch {
		case err != nil:
			cached = []PinFinding{{Check: CheckLookupFailed, Severity: SeverityNote, Detail: "resolving image tag: " + err.Error()}}
		case got != ref.Digest:
			cached = []PinFinding{{Check: CheckMovedTag, Severity: SeverityError, ResolvedSHA: got,
				Detail: fmt.Sprintf("tag %s now resolves to %s, pinned %s: the tag was repointed, or the pin never matched it",
					tag, shortDigest(got), shortDigest(ref.Digest))}}
		default:
			cached = []PinFinding{}
		}
		v.mu.Lock()
		v.memo[key] = cached
		v.mu.Unlock()
	}

	out := make([]PinFinding, 0, len(cached))
	for _, c := range cached {
		f := base
		f.Tag, f.PinnedSHA = tag, ref.Digest
		f.Check, f.Severity, f.Detail, f.ResolvedSHA = c.Check, c.Severity, c.Detail, c.ResolvedSHA
		out = append(out, f)
	}
	return out
}

func shortDigest(d string) string {
	if h, ok := strings.CutPrefix(d, "sha256:"); ok && len(h) > 12 {
		return "sha256:" + h[:12]
	}
	return d
}

var tfSourceLineRe = regexp.MustCompile(`(?m)^\s*source\s*=`)

// verifyTerraform checks module sources: a registry version or a git ref that
// is not a full commit SHA can be moved by the publisher.
func verifyTerraform(file string, content []byte) []PinFinding {
	hf, diags := hclwrite.ParseConfig(content, file, hcl.Pos{Line: 1, Column: 1})
	if hf == nil || diags.HasErrors() {
		return nil
	}
	text := string(content)
	var out []PinFinding
	for _, block := range hf.Body().Blocks() {
		if block.Type() != "module" {
			continue
		}
		src := GetStringValue(block, "source")
		if src == "" || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") {
			continue
		}
		base := PinFinding{File: file, Line: lineOf(text, `"`+src+`"`), Kind: KindModule, Ref: src}
		if base.Line > 0 {
			// Suppression is read from the source = line itself.
			line := strings.Split(text, "\n")[base.Line-1]
			if ok, _ := parseSuppression(line); ok && tfSourceLineRe.MatchString(line) {
				continue
			}
		}
		ref := moduleSourceRef(src)
		switch {
		case isFullSHA(ref):
			continue
		case ref != "":
			base.Tag = ref
			out = append(out, with(base, CheckUnpinned, SeverityError, "git ref "+ref+" can be moved; pin a commit SHA (ghat swipe)"))
		case strings.Contains(src, "::") || strings.HasPrefix(src, "github.com/") || strings.HasPrefix(src, "git@"):
			out = append(out, with(base, CheckUnpinned, SeverityError, "git source with no ?ref= follows the default branch"))
		default:
			if ver := GetStringValue(block, "version"); ver != "" {
				base.Tag = ver
				out = append(out, with(base, CheckUnpinned, SeverityError,
					"registry version "+ver+" can be repointed by the publisher; pin a git commit (ghat swipe)"))
			} else {
				out = append(out, with(base, CheckUnpinned, SeverityError, "registry module with no version"))
			}
		}
	}
	return out
}

// helmLock loads the lock once per run. An unreadable lock yields one warning,
// returned by the first caller only.
func (v *Verifier) helmLock() (*HelmLock, []PinFinding) {
	st := v.helm
	st.once.Do(func() {
		l, err := LoadHelmLock(v.opts.HelmLockRoot)
		if err != nil {
			st.warn = []PinFinding{{Kind: KindHelm, Ref: HelmLockFile, Check: CheckLookupFailed,
				Severity: SeverityWarning, Detail: "helm lock unreadable: " + err.Error()}}
			return
		}
		st.lock = l
	})
	st.mu.Lock()
	defer st.mu.Unlock()
	w := st.warn
	st.warn = nil
	return st.lock, w
}

// verifyHelm compares each locked classic chart version with what its
// repository serves now. Refs the lock does not record yield nothing here.
func (v *Verifier) verifyHelm(file string, content []byte) []PinFinding {
	lock, warn := v.helmLock()
	out := warn
	for i := range out {
		out[i].File = file
	}
	if lock == nil {
		return out
	}
	for _, ref := range AnalyzeHelm(file, content) {
		if !helmLockEligible(ref) {
			continue
		}
		entry, ok := lock.Lookup(ref.Repository, ref.Chart, ref.Version)
		if !ok {
			continue
		}
		base := PinFinding{File: file, Line: ref.Line, Kind: KindHelm,
			Ref: ref.Repository + "/" + ref.Chart + "@" + ref.Version}
		for _, c := range v.helmCompare(ref, entry.Digest) {
			f := base
			f.Check, f.Severity, f.Detail, f.PinnedSHA, f.ResolvedSHA = c.Check, c.Severity, c.Detail, c.PinnedSHA, c.ResolvedSHA
			out = append(out, f)
		}
	}
	return out
}

func (v *Verifier) helmCompare(ref HelmChartRef, recorded string) []PinFinding {
	key := "helm|" + ref.Repository + "|" + ref.Chart + "|" + ref.Version + "|" + recorded
	v.mu.Lock()
	cached, ok := v.memo[key]
	v.mu.Unlock()
	if ok {
		return cached
	}
	idx, err := v.helmIndexFor(ref.Repository)
	var got string
	found := false
	if err == nil {
		got, _, found = idx.Find(ref.Chart, ref.Version)
	}
	switch {
	case err != nil:
		cached = []PinFinding{{Check: CheckLookupFailed, Severity: SeverityNote, Detail: "fetching helm index: " + err.Error()}}
	case !found && idx.Has(ref.Chart, ref.Version):
		// Listed without a valid digest while the lock holds one: a republish
		// (or a poisoned index) that dropped the digest must not pass.
		cached = []PinFinding{{Check: CheckMovedTag, Severity: SeverityError, PinnedSHA: recorded,
			Detail: fmt.Sprintf("chart version %s is in the repository index but no longer carries a digest, the lock recorded %s: the version was republished",
				ref.Version, shortDigest(recorded))}}
	case !found:
		cached = []PinFinding{{Check: CheckLookupFailed, Severity: SeverityNote,
			Detail: "version " + ref.Version + " of chart " + ref.Chart + " is not in the repository index"}}
	case got != recorded:
		cached = []PinFinding{{Check: CheckMovedTag, Severity: SeverityError, PinnedSHA: recorded, ResolvedSHA: got,
			Detail: fmt.Sprintf("chart version %s now has digest %s, the lock recorded %s: the version was republished",
				ref.Version, shortDigest(got), shortDigest(recorded))}}
	default:
		cached = []PinFinding{}
	}
	v.mu.Lock()
	v.memo[key] = cached
	v.mu.Unlock()
	return cached
}
