package core

import (
	"testing"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
)

// tagRepo builds an in-memory repo with one commit per tag, each dated daysAgo.
func tagRepo(t *testing.T, tags map[string]int) (*git.Repository, map[string]string) {
	t.Helper()
	repo, err := git.Init(memory.NewStorage(), memfs.New())
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	shas := map[string]string{}
	for name, daysAgo := range tags {
		when := time.Now().Add(-time.Duration(daysAgo) * 24 * time.Hour)
		h, err := wt.Commit("release "+name, &git.CommitOptions{
			AllowEmptyCommits: true,
			Author:            &object.Signature{Name: "t", Email: "t@example.com", When: when},
			Committer:         &object.Signature{Name: "t", Email: "t@example.com", When: when},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repo.CreateTag(name, h, nil); err != nil {
			t.Fatal(err)
		}
		shas[name] = h.String()
	}
	return repo, shas
}

func TestPickRepoTag(t *testing.T) {
	repo, shas := tagRepo(t, map[string]int{"v1.0.0": 30, "v1.1.0": 10, "v1.2.0": 1, "v2.0.0-rc1": 0})

	sha, tag, err := pickRepoTag(repo, 0)
	if err != nil || tag != "v1.2.0" || sha != shas["v1.2.0"] {
		t.Fatalf("no cooldown: got %s %s %v, want v1.2.0 (prerelease ignored)", tag, sha, err)
	}

	sha, tag, err = pickRepoTag(repo, 5)
	if err != nil || tag != "v1.1.0" || sha != shas["v1.1.0"] {
		t.Fatalf("5 day cooldown: got %s %v, want v1.1.0", tag, err)
	}

	if _, _, err = pickRepoTag(repo, 90); err == nil {
		t.Fatal("90 day cooldown: want an error when nothing is old enough")
	}
}

func TestSplitGitSubdir(t *testing.T) {
	cases := []struct{ in, root, sub string }{
		{"https://gitlab.com/g/mod.git", "https://gitlab.com/g/mod.git", ""},
		{"https://gitlab.com/g/mod.git//modules/x", "https://gitlab.com/g/mod.git", "//modules/x"},
		{"https://gitlab.com/g/mod", "https://gitlab.com/g/mod", ""},
	}
	for _, c := range cases {
		root, sub := splitGitSubdir(c.in)
		if root != c.root || sub != c.sub {
			t.Errorf("splitGitSubdir(%q) = %q, %q; want %q, %q", c.in, root, sub, c.root, c.sub)
		}
	}
}
