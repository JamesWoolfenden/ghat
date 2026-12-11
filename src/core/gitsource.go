package core

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
	"golang.org/x/mod/semver"
)

// pickRepoTag returns the commit SHA and name of the highest stable semver tag
// in repo. With days > 0 only tags whose commit is at least that old qualify, so
// a tag whose date cannot be read is never chosen: a cooldown that fails open is
// no cooldown. It works from the clone itself, so it needs no host API and
// covers any git server (GitLab, Bitbucket, self-hosted).
func pickRepoTag(repo *git.Repository, days uint) (sha, tag string, err error) {
	tags, err := repo.Tags()
	if err != nil {
		return "", "", err
	}
	defer tags.Close()

	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	bestV := ""

	err = tags.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().Short()
		v := coerceSemver(name)
		if v == "" || semver.Prerelease(v) != "" {
			return nil
		}
		if bestV != "" && semver.Compare(v, bestV) <= 0 {
			return nil
		}
		commit, cerr := tagCommit(repo, ref)
		if cerr != nil {
			return nil // cannot resolve or date it: not a candidate
		}
		if days > 0 && commit.Committer.When.After(cutoff) {
			return nil
		}
		bestV, sha, tag = v, commit.Hash.String(), name
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if tag == "" {
		if days > 0 {
			return "", "", fmt.Errorf("no stable tag is older than %d days", days)
		}
		return "", "", fmt.Errorf("no stable semver tag found")
	}
	return sha, tag, nil
}

// tagCommit resolves a lightweight or annotated tag to its commit.
func tagCommit(repo *git.Repository, ref *plumbing.Reference) (*object.Commit, error) {
	if annotated, err := repo.TagObject(ref.Hash()); err == nil {
		return annotated.Commit()
	}
	return repo.CommitObject(ref.Hash())
}

// latestRemoteTag clones a non-GitHub git module source and returns the newest
// tag's commit SHA and name, honouring the --stable cooldown.
func (f *Flags) latestRemoteTag(url string) (string, string, error) {
	repo, err := git.Clone(memory.NewStorage(), nil, &git.CloneOptions{
		URL:  url,
		Tags: git.AllTags,
	})
	if err != nil {
		return "", "", fmt.Errorf("failed to clone %s: %w", url, err)
	}
	var days uint
	if f.Days != nil {
		days = *f.Days
	}
	return pickRepoTag(repo, days)
}

// splitGitSubdir separates a module's repository URL from a trailing //subdir.
func splitGitSubdir(source string) (root, subdir string) {
	scheme := ""
	if i := strings.Index(source, "://"); i >= 0 {
		scheme, source = source[:i+3], source[i+3:]
	}
	if i := strings.Index(source, "//"); i >= 0 {
		return scheme + source[:i], source[i:]
	}
	return scheme + source, ""
}

// remoteTagSHA clones a non-GitHub git module source and resolves an existing
// tag to the commit it points at, so a pinned ?ref=tag becomes ?ref=sha.
func remoteTagSHA(url, tag string) (string, error) {
	repo, err := git.Clone(memory.NewStorage(), nil, &git.CloneOptions{URL: url, Tags: git.AllTags})
	if err != nil {
		return "", fmt.Errorf("failed to clone %s: %w", url, err)
	}
	ref, err := repo.Tag(tag)
	if err != nil {
		return "", fmt.Errorf("tag %s not found in %s: %w", tag, url, err)
	}
	commit, err := tagCommit(repo, ref)
	if err != nil {
		return "", err
	}
	return commit.Hash.String(), nil
}

// refTag is one tag as printed by git for-each-ref: its name, the commit it
// resolves to and when that commit was made (zero when git gave no date).
type refTag struct {
	name string
	sha  string
	when time.Time
}

// parseTagRefs reads `git for-each-ref` output in the tab-separated form
// name, objectname, *objectname, committerdate:unix, *committerdate:unix. The
// starred fields are only set for annotated tags, where they name the commit.
func parseTagRefs(out string) []refTag {
	var tags []refTag
	for _, line := range strings.Split(out, "\n") {
		cols := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(cols) < 5 || cols[0] == "" {
			continue
		}
		sha, stamp := cols[1], cols[3]
		if cols[2] != "" {
			sha, stamp = cols[2], cols[4]
		}
		t := refTag{name: cols[0], sha: sha}
		if secs, err := strconv.ParseInt(stamp, 10, 64); err == nil && secs > 0 {
			t.when = time.Unix(secs, 0)
		}
		tags = append(tags, t)
	}
	return tags
}

// pickRefTag chooses the highest stable semver tag at least days old. A tag
// with no date never qualifies when a cooldown is set.
func pickRefTag(tags []refTag, days uint, now time.Time) (sha, tag string, err error) {
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	bestV := ""
	for _, t := range tags {
		v := coerceSemver(t.name)
		if v == "" || semver.Prerelease(v) != "" {
			continue
		}
		if bestV != "" && semver.Compare(v, bestV) <= 0 {
			continue
		}
		if days > 0 && (t.when.IsZero() || t.when.After(cutoff)) {
			continue
		}
		bestV, sha, tag = v, t.sha, t.name
	}
	if tag == "" {
		if days > 0 {
			return "", "", fmt.Errorf("no stable tag is older than %d days", days)
		}
		return "", "", fmt.Errorf("no stable semver tag found")
	}
	return sha, tag, nil
}

// getLatestTagViaGitBefore is getLatestTagViaGit with a --stable cooldown.
// ls-remote carries no dates, so with days > 0 it makes a blobless bare clone
// (commits only) through the user's git, keeping their credential helpers, and
// reads the commit dates from it.
func getLatestTagViaGitBefore(repoURL string, days uint) (sha, tag string, err error) {
	if days == 0 {
		return getLatestTagViaGit(repoURL)
	}
	dir, err := os.MkdirTemp("", "ghat-tags-*")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// #nosec G204 - repoURL comes from a tracked config the user already trusts
	// git to clone; it is a discrete argv element, never run through a shell.
	if out, cerr := exec.Command("git", "clone", "--bare", "--quiet", "--filter=blob:none", "--", repoURL, dir).CombinedOutput(); cerr != nil {
		return "", "", fmt.Errorf("git clone %s: %w: %s", repoURL, cerr, strings.TrimSpace(string(out)))
	}
	format := "%(refname:short)%09%(objectname)%09%(*objectname)%09%(committerdate:unix)%09%(*committerdate:unix)"
	out, err := exec.Command("git", "-C", dir, "for-each-ref", "--format="+format, "refs/tags").Output()
	if err != nil {
		return "", "", gitErr("for-each-ref", err)
	}
	return pickRefTag(parseTagRefs(string(out)), days, time.Now())
}

// latestTagViaGit resolves the newest tag of a non-GitHub repo, honouring the
// --stable cooldown when set.
func (f *Flags) latestTagViaGit(repoURL string) (sha, tag string, err error) {
	return latestTagViaGitDays(repoURL, f.Days)
}

// latestTagViaGitDays is latestTagViaGit with the cooldown given explicitly.
func latestTagViaGitDays(repoURL string, days *uint) (sha, tag string, err error) {
	if days == nil {
		return getLatestTagViaGit(repoURL)
	}
	return getLatestTagViaGitBefore(repoURL, *days)
}
