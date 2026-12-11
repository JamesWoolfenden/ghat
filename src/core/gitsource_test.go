package core

import (
	"os"
	"os/exec"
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

func TestPickRefTag(t *testing.T) {
	now := time.Now()
	ago := func(d int) time.Time { return now.Add(-time.Duration(d) * 24 * time.Hour) }
	tags := []refTag{
		{"v1.0.0", "a", ago(30)}, {"v1.1.0", "b", ago(10)}, {"v1.2.0", "c", ago(1)},
		{"v1.3.0", "d", time.Time{}}, {"v2.0.0-rc1", "e", ago(40)},
	}

	if _, tag, err := pickRefTag(tags, 0, now); err != nil || tag != "v1.3.0" {
		t.Fatalf("no cooldown: got %s %v, want v1.3.0", tag, err)
	}
	sha, tag, err := pickRefTag(tags, 5, now)
	if err != nil || tag != "v1.1.0" || sha != "b" {
		t.Fatalf("5 days: got %s %s %v, want v1.1.0 (v1.3.0 has no date, never chosen)", tag, sha, err)
	}
	if _, _, err := pickRefTag(tags, 90, now); err == nil {
		t.Fatal("90 days: want an error")
	}
}

func TestParseTagRefs(t *testing.T) {
	out := "v1.0.0\tlight\t\t1700000000\t\n" +
		"v1.1.0\ttagobj\tcommit1\t1\t1700086400\n" +
		"junk\n"
	got := parseTagRefs(out)
	if len(got) != 2 {
		t.Fatalf("got %d tags, want 2", len(got))
	}
	if got[0].sha != "light" || got[0].when.Unix() != 1700000000 {
		t.Errorf("lightweight tag parsed wrong: %+v", got[0])
	}
	if got[1].sha != "commit1" || got[1].when.Unix() != 1700086400 {
		t.Errorf("annotated tag must use the commit sha and date: %+v", got[1])
	}
}

func TestGetLatestTagViaGitBefore(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run(nil, "init", "-q")
	run(nil, "config", "user.email", "t@example.com")
	run(nil, "config", "user.name", "t")
	for tag, daysAgo := range map[string]int{"v1.0.0": 30, "v1.1.0": 10, "v1.2.0": 1} {
		stamp := time.Now().Add(-time.Duration(daysAgo) * 24 * time.Hour).Format(time.RFC3339)
		env := []string{"GIT_AUTHOR_DATE=" + stamp, "GIT_COMMITTER_DATE=" + stamp}
		run(env, "commit", "-q", "--allow-empty", "-m", tag)
		run(env, "tag", "-a", "-m", tag, tag) // annotated, so the *commit* date must be used
	}

	_, tag, err := getLatestTagViaGitBefore(dir, 5)
	if err != nil || tag != "v1.1.0" {
		t.Fatalf("5 day cooldown: got %q %v, want v1.1.0", tag, err)
	}
	if _, _, err := getLatestTagViaGitBefore(dir, 90); err == nil {
		t.Fatal("90 day cooldown: want an error when nothing is old enough")
	}
}
