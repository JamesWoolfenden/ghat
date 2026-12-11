package core

import (
	"fmt"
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
