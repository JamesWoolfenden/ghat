package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type OrgFlags struct {
	Provider        string // "github" (default) or "gitlab"
	BaseURL         string // self-hosted API root, e.g. https://gitlab.example.com
	Owner           string
	Repos           []string // explicit list; if set, Owner/Limit are ignored
	Token           string   // PAT for Provider (clone/push/PR)
	GitHubToken     string   // separate PAT for api.github.com lookups during the sweep
	Branch          string
	Offset          int
	Limit           int
	DryRun          bool
	OpenPR          bool
	AutoMerge       bool
	Threshold       int  // pause when fewer than this many API requests remain
	Stable          uint // --stable cooldown in days applied to every update (0 = none)
	PinOnly         bool // pin what is written without moving to a newer version
	AcceptMovedTags bool // write the new pin when a pinned tag has moved
	// Check runs ghat check on each clone instead of sweeping: report only,
	// nothing is committed, pushed or opened.
	Check   bool
	Offline bool // with Check: static checks only

	verifier    *Verifier // shared across repos so common actions are looked up once
	Parallelism int       // number of repos to process concurrently (0/1 = sequential)
}

type RepoResult struct {
	Repo   string   `json:"repo"`
	Status string   `json:"status"` // "pinned", "already-pinned", "pr-open", "error"
	PRUrl  string   `json:"pr_url,omitempty"`
	Error  error    `json:"-"`
	Gaps   []string `json:"gaps,omitempty"`
	// MovedTags are pinned tags that now resolve elsewhere; their old pins
	// were kept.
	MovedTags []string `json:"moved_tags,omitempty"`
	// Findings are set in --check mode, with paths relative to the repo root.
	Findings []PinFinding `json:"findings,omitempty"`
}

// MarshalJSON writes Error as its message.
func (r RepoResult) MarshalJSON() ([]byte, error) {
	type plain RepoResult
	out := struct {
		plain
		Error string `json:"error,omitempty"`
	}{plain: plain(r)}
	if r.Error != nil {
		out.Error = r.Error.Error()
	}
	return json.Marshal(out)
}

// gapPattern describes a version-pinning pattern ghat does not yet handle.
type gapPattern struct {
	label string
	re    *regexp.Regexp
	globs []string
}

var gapPatterns = []gapPattern{
	{"go install @version", regexp.MustCompile(`go install .+@v[0-9]`), []string{"*.sh", "Makefile", "*.mk", "Dockerfile*", "*.dockerfile"}},
	{"pip install pinned", regexp.MustCompile(`pip install [^-].+==[0-9]`), []string{"*.sh", "Makefile", "*.mk", "Dockerfile*", "*.dockerfile", "requirements*.txt"}},
	{"npm/yarn add pinned", regexp.MustCompile(`(npm install|yarn add) .+@[0-9]`), []string{"*.sh", "Makefile", "*.mk"}},
	{"apk add pinned", regexp.MustCompile(`apk add .+=[0-9]`), []string{"Dockerfile*", "*.dockerfile", "*.sh"}},
	{"apt-get install pinned", regexp.MustCompile(`apt-get install .+=[0-9]`), []string{"Dockerfile*", "*.dockerfile", "*.sh"}},
	{"curl release download", regexp.MustCompile(`curl .+releases/download`), []string{"*.sh", "Makefile", "*.mk", "Dockerfile*", "*.dockerfile"}},
	{"wget release download", regexp.MustCompile(`wget .+releases/download`), []string{"*.sh", "Makefile", "*.mk", "Dockerfile*", "*.dockerfile"}},
	{"gem install versioned", regexp.MustCompile(`gem install .+ -v [0-9]`), []string{"*.sh", "Makefile", "*.mk", "Dockerfile*", "*.dockerfile"}},
}

func (o *OrgFlags) RunBulk() ([]RepoResult, error) {
	host, err := newHost(o.Provider, o.Owner, o.Token, o.BaseURL)
	if err != nil {
		return nil, err
	}

	var repos []hostRepo
	if len(o.Repos) > 0 {
		for _, name := range o.Repos {
			r, err := host.RepoFromName(name)
			if err != nil {
				return nil, fmt.Errorf("resolving --repo %s: %w", name, err)
			}
			repos = append(repos, r)
		}
	} else {
		repos, err = host.ListRepos()
		if err != nil {
			return nil, fmt.Errorf("listing repos: %w", err)
		}
		if o.Offset > 0 {
			if o.Offset >= len(repos) {
				return nil, nil
			}
			repos = repos[o.Offset:]
		}
		if o.Limit > 0 && len(repos) > o.Limit {
			repos = repos[:o.Limit]
		}
	}

	log.Info().Int("total", len(repos)).Msg("processing repos")
	if o.Check {
		o.verifier = NewVerifier(VerifyOptions{GitHubToken: o.githubToken(), Online: !o.Offline, Stable: o.Stable})
	}

	results := make([]RepoResult, len(repos))
	if o.Parallelism <= 1 {
		for i, repo := range repos {
			log.Info().Msgf("[%d/%d] %s", i+1, len(repos), repo.Name)
			results[i] = o.processRepo(host, repo)
			if results[i].Error != nil {
				log.Warn().Err(results[i].Error).Str("repo", repo.Name).Msg("skipping")
			}
			host.WaitForRateLimit(o.Threshold)
		}
		return results, nil
	}

	// Parallel mode: bounded worker pool. Each goroutine works in its own temp
	// dir, so clones/sweeps are fully independent. Rate-limit checks are
	// serialized with a mutex to avoid a thundering-herd of /rate_limit calls.
	p := o.Parallelism
	sem := make(chan struct{}, p)
	var wg sync.WaitGroup
	var rlMu sync.Mutex

	for i, repo := range repos {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, r hostRepo) {
			defer wg.Done()
			defer func() { <-sem }()
			log.Info().Msgf("[%d/%d] %s", idx+1, len(repos), r.Name)
			results[idx] = o.processRepo(host, r)
			if results[idx].Error != nil {
				log.Warn().Err(results[idx].Error).Str("repo", r.Name).Msg("skipping")
			}
			rlMu.Lock()
			host.WaitForRateLimit(o.Threshold)
			rlMu.Unlock()
		}(i, repo)
	}
	wg.Wait()
	return results, nil
}

// githubToken is the token for api.github.com lookups: the separate GitHub
// token, or the host token when the host is GitHub.
func (o *OrgFlags) githubToken() string {
	if o.GitHubToken == "" && !strings.EqualFold(o.Provider, "gitlab") {
		return o.Token
	}
	return o.GitHubToken
}

// checkRepo clones repo and runs the pin checks over it. It never writes to
// the repository.
func (o *OrgFlags) checkRepo(repo hostRepo) RepoResult {
	result := RepoResult{Repo: repo.Name}
	dir, err := os.MkdirTemp("", "ghat-check-*")
	if err != nil {
		result.Status, result.Error = "error", fmt.Errorf("mktemp: %w", err)
		return result
	}
	defer func() { _ = os.RemoveAll(dir) }()

	if out, err := exec.Command("git", "clone", "--depth=1", "--quiet", repo.CloneURL, dir).CombinedOutput(); err != nil {
		result.Status, result.Error = "error", fmt.Errorf("clone: %w: %s", err, strings.TrimSpace(string(out)))
		return result
	}

	f := &Flags{Directory: dir, TrustedRegistries: LoadConfig(dir).TrustedRegistries}
	findings, err := f.checkPinsWith(o.verifier)
	if err != nil {
		result.Status, result.Error = "error", fmt.Errorf("check: %w", err)
		return result
	}
	for i := range findings {
		if rel, err := filepath.Rel(dir, findings[i].File); err == nil && !strings.HasPrefix(rel, "..") {
			findings[i].File = filepath.ToSlash(rel)
		}
	}
	result.Findings = findings
	result.Status = "clean"
	if len(findings) > 0 {
		result.Status = "findings"
	}
	return result
}

func (o *OrgFlags) processRepo(host hostProvider, repo hostRepo) RepoResult {
	if o.Check {
		return o.checkRepo(repo)
	}
	result := RepoResult{Repo: repo.Name}

	// If a PR/MR is already open, still re-run and force-push so the branch
	// stays current — the existing PR picks up the new commits automatically.
	// Only skip PR creation at the end. A failed check is non-fatal: CreatePR
	// will surface the real error and its fallback re-checks PRExists.
	prAlreadyOpen, existingPRUrl, existingMergeID, err := host.PRExists(repo, o.Branch)
	if err != nil {
		log.Warn().Err(err).Str("repo", repo.Name).Msg("PR existence check failed; continuing")
	}

	dir, err := os.MkdirTemp("", "ghat-*")
	if err != nil {
		result.Status = "error"
		result.Error = fmt.Errorf("mktemp: %w", err)
		return result
	}
	defer func() { _ = os.RemoveAll(dir) }()

	if out, err := exec.Command("git", "clone", "--depth=1", "--quiet", repo.CloneURL, dir).CombinedOutput(); err != nil {
		result.Status = "error"
		result.Error = fmt.Errorf("clone: %w: %s", err, strings.TrimSpace(string(out)))
		return result
	}

	// Raise log level for the sweep so per-file info chatter is suppressed;
	// only warnings (SUPPLY CHAIN RISK, updated, errors) will show.
	prev := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.WarnLevel)
	defer zerolog.SetGlobalLevel(prev)

	// Always write to the temp clone so git status accurately reflects what
	// changed. o.DryRun only controls whether we push and open a PR.
	ghToken := o.GitHubToken
	if ghToken == "" && !strings.EqualFold(o.Provider, "gitlab") {
		ghToken = o.Token
	}
	myFlags := &Flags{
		Directory:       dir,
		GitHubToken:     ghToken,
		DryRun:          false,
		ContinueOnError: true,
		Silent:          true,
	}
	days := o.Stable
	myFlags.Days = &days
	myFlags.PinOnly = o.PinOnly
	if err := myFlags.InitializeCache(); err != nil {
		result.Status = "error"
		result.Error = fmt.Errorf("cache init: %w", err)
		return result
	}
	myFlags.AcceptMovedTags = o.AcceptMovedTags
	if err := myFlags.Action(ActionSweep); err != nil {
		// A moved tag keeps its old pin and the rest of the sweep still
		// applies; report it and carry on so the repo's other pins land.
		var moved *MovedTagsError
		if !errors.As(err, &moved) || !onlyMovedTags(err) {
			result.Status = "error"
			result.Error = fmt.Errorf("sweep: %w", err)
			return result
		}
		result.MovedTags = moved.Refs
	}

	result.Gaps = scanGaps(dir)

	// check for changes
	out, _ := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
	if len(strings.TrimSpace(string(out))) == 0 {
		result.Status = "already-pinned"
		return result
	}

	// Describe the change for reviewers before it is committed.
	body := buildPRBody(dir, ghToken)

	// dry-run: report what would change but don't push
	if o.DryRun || !o.OpenPR {
		result.Status = "pinned"
		return result
	}

	defaultBranch, _ := exec.Command("git", "-C", dir, "symbolic-ref", "--short", "HEAD").Output()
	base := strings.TrimSpace(string(defaultBranch))

	if out, err := exec.Command("git", "-C", dir, "checkout", "-b", o.Branch).CombinedOutput(); err != nil {
		result.Status = "error"
		result.Error = fmt.Errorf("checkout: %w: %s", err, strings.TrimSpace(string(out)))
		return result
	}

	exec.Command("git", "-C", dir, "add", "-A").Run()                                                          //nolint:errcheck
	exec.Command("git", "-C", dir, "commit", "-m", "chore: pin dependencies to immutable SHAs via ghat").Run() //nolint:errcheck

	// --force is intentional: this is our automation branch created from a fresh
	// shallow clone. --force-with-lease fails on shallow clones because git has no
	// remote tracking ref for branches it never fetched.
	if out, err := exec.Command("git", "-C", dir, "push", "--force", "origin", o.Branch).CombinedOutput(); err != nil {
		result.Status = "error"
		result.Error = fmt.Errorf("push: %w: %s", err, strings.TrimSpace(string(out)))
		return result
	}

	if prAlreadyOpen {
		result.Status = "pr-open"
		result.PRUrl = existingPRUrl
		log.Warn().Str("repo", repo.Name).Str("pr", existingPRUrl).Msg("branch updated, existing PR refreshed")
		if o.AutoMerge && existingMergeID != "" {
			if err := host.EnableAutoMerge(existingMergeID); err != nil {
				log.Warn().Err(err).Msg("auto-merge not enabled")
			}
		}
		return result
	}

	prURL, mergeID, err := host.CreatePR(repo, o.Branch, base, body)
	if err != nil {
		if open, prURL, mergeID, _ := host.PRExists(repo, o.Branch); open {
			result.Status = "pr-open"
			result.PRUrl = prURL
			log.Warn().Str("repo", repo.Name).Str("pr", prURL).Msg("PR already existed, branch updated")
			if o.AutoMerge && mergeID != "" {
				if err := host.EnableAutoMerge(mergeID); err != nil {
					log.Warn().Err(err).Msg("auto-merge not enabled")
				}
			}
			return result
		}
		result.Status = "error"
		result.Error = fmt.Errorf("create PR: %w", err)
		return result
	}

	result.Status = "pinned"
	result.PRUrl = prURL
	log.Warn().Str("repo", repo.Name).Str("pr", prURL).Msg("PR opened")
	if o.AutoMerge && mergeID != "" {
		if err := host.EnableAutoMerge(mergeID); err != nil {
			log.Warn().Err(err).Msg("auto-merge not enabled")
		}
	}
	return result
}

// CreateLocalPR checks for git changes in dir, then commits them to a branch and
// opens a PR. Returns (prURL, changed, error). If no changes, changed is false.
// If OpenPR is false, changed is still reported but no branch/PR is created.
func (f *Flags) CreateLocalPR(dir string) (string, bool, error) {
	out, _ := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
	if len(strings.TrimSpace(string(out))) == 0 {
		return "", false, nil
	}
	if !f.OpenPR {
		return "", true, nil
	}

	defaultBranch, _ := exec.Command("git", "-C", dir, "symbolic-ref", "--short", "HEAD").Output()
	base := strings.TrimSpace(string(defaultBranch))

	remoteOut, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", true, fmt.Errorf("get remote URL: %w", err)
	}
	provider, repoName, baseURL, err := parseRemoteURL(strings.TrimSpace(string(remoteOut)))
	if err != nil {
		return "", true, fmt.Errorf("parse remote URL: %w", err)
	}

	branch := f.Branch
	if branch == "" {
		branch = "ghat/pin-dependencies"
	}

	host, err := newHost(provider, "", f.PRToken, baseURL)
	if err != nil {
		return "", true, fmt.Errorf("create host: %w", err)
	}
	repo, err := host.RepoFromName(repoName)
	if err != nil {
		return "", true, fmt.Errorf("resolve repo: %w", err)
	}

	prAlreadyOpen, existingPRUrl, existingMergeID, _ := host.PRExists(repo, branch)
	body := buildPRBody(dir, f.GitHubToken)

	// -B creates the branch if it doesn't exist, or resets it to HEAD if it does.
	if out, err := exec.Command("git", "-C", dir, "checkout", "-B", branch).CombinedOutput(); err != nil {
		return "", true, fmt.Errorf("checkout: %w: %s", err, strings.TrimSpace(string(out)))
	}
	exec.Command("git", "-C", dir, "add", "-A").Run()                                                          //nolint:errcheck
	exec.Command("git", "-C", dir, "commit", "-m", "chore: pin dependencies to immutable SHAs via ghat").Run() //nolint:errcheck

	if out, err := exec.Command("git", "-C", dir, "push", "--force", "origin", branch).CombinedOutput(); err != nil {
		return "", true, fmt.Errorf("push: %w: %s", err, strings.TrimSpace(string(out)))
	}

	if prAlreadyOpen {
		if f.AutoMerge && existingMergeID != "" {
			_ = host.EnableAutoMerge(existingMergeID)
		}
		return existingPRUrl, true, nil
	}

	prURL, mergeID, err := host.CreatePR(repo, branch, base, body)
	if err != nil {
		if open, u, mid, _ := host.PRExists(repo, branch); open {
			if f.AutoMerge && mid != "" {
				_ = host.EnableAutoMerge(mid)
			}
			return u, true, nil
		}
		return "", true, fmt.Errorf("create PR: %w", err)
	}

	if f.AutoMerge && mergeID != "" {
		_ = host.EnableAutoMerge(mergeID)
	}
	return prURL, true, nil
}

// parseRemoteURL extracts the provider, owner/repo name, and base URL from a
// git remote (HTTPS or SSH format).
func parseRemoteURL(remoteURL string) (provider, repoName, baseURL string, err error) {
	if strings.HasPrefix(remoteURL, "git@") {
		rest := strings.TrimPrefix(remoteURL, "git@")
		host, path, ok := strings.Cut(rest, ":")
		if !ok {
			return "", "", "", fmt.Errorf("cannot parse SSH remote: %s", remoteURL)
		}
		repo := strings.TrimSuffix(path, ".git")
		if strings.Contains(host, "github") {
			return "github", repo, "", nil
		}
		return "gitlab", repo, "https://" + host, nil
	}

	u, err := url.Parse(remoteURL)
	if err != nil {
		return "", "", "", fmt.Errorf("cannot parse remote URL: %w", err)
	}
	repo := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), ".git")
	if strings.Contains(u.Hostname(), "github") {
		return "github", repo, "", nil
	}
	return "gitlab", repo, u.Scheme + "://" + u.Host, nil
}

func scanGaps(dir string) []string {
	var found []string
	entries, err := GetFiles(dir)
	if err != nil {
		return nil
	}
	for _, file := range entries {
		base := filepath.Base(file)
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			rel = file
		}
		content, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, p := range gapPatterns {
			if !matchesGlob(base, p.globs) {
				continue
			}
			for i, line := range strings.Split(string(content), "\n") {
				if p.re.MatchString(line) {
					found = append(found, fmt.Sprintf("%s | %s:%d", p.label, rel, i+1))
				}
			}
		}
	}
	return found
}

func matchesGlob(name string, globs []string) bool {
	for _, g := range globs {
		if ok, _ := filepath.Match(g, name); ok {
			return true
		}
		if strings.HasPrefix(g, "Dockerfile") && strings.HasPrefix(name, "Dockerfile") {
			return true
		}
	}
	return false
}
