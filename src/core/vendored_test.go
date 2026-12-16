package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The writers must never touch dependency directories or testdata: files
// there belong to third parties (or are fixtures) and are not this
// repository's to pin. These tests run the real commands over a tree, so a
// writer that bypasses the shared file walk is caught.

const vendoredUnpinnedWorkflow = `on: push
jobs:
  b:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
`

const vendoredUnpinnedDockerfile = "FROM node:20\n"

var skippedDirs = []string{
	"node_modules/pkg",
	"web/node_modules/@scope/pkg",
	"vendor/github.com/x/y",
	".venv/lib",
	".terraform/modules/m",
	"testdata",
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func assertUnchanged(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s was modified:\n%s", rel, got)
		}
	}
}

// swot over a tree whose own workflows are already pinned must make no
// lookups at all: the only unpinned refs live in skipped directories.
func TestSwot_SkipsVendoredAndTestdata(t *testing.T) {
	noNetwork(t)
	root := t.TempDir()
	skipped := map[string]string{}
	for _, d := range skippedDirs {
		skipped[d+"/.github/workflows/ci.yml"] = vendoredUnpinnedWorkflow
		skipped[d+"/action.yml"] = "runs:\n  using: composite\n  steps:\n    - uses: actions/checkout@v4\n"
	}
	writeTree(t, root, skipped)
	writeTree(t, root, map[string]string{".github/workflows/ci.yml": "on: push\njobs: {}\n"})

	f := &Flags{Directory: root}
	if err := f.Action(ActionSwot); err != nil {
		t.Fatalf("swot: %v", err)
	}
	assertUnchanged(t, root, skipped)
}

// dock must not resolve or rewrite images in skipped directories, while still
// pinning the repository's own Dockerfile.
func TestDock_SkipsVendoredAndTestdata(t *testing.T) {
	resolved := stubImageDigests(t, "sha256:"+strings.Repeat("a", 64))
	root := t.TempDir()
	skipped := map[string]string{}
	for _, d := range skippedDirs {
		skipped[d+"/Dockerfile"] = "FROM vendored/image:1\n"
	}
	writeTree(t, root, skipped)
	writeTree(t, root, map[string]string{"Dockerfile": vendoredUnpinnedDockerfile})

	f := &Flags{Directory: root}
	if err := f.Action(ActionDock); err != nil {
		t.Fatalf("dock: %v", err)
	}
	assertUnchanged(t, root, skipped)
	for _, r := range *resolved {
		if strings.Contains(r, "vendored/image") {
			t.Errorf("looked up an image from a skipped directory: %s", r)
		}
	}
	own, _ := os.ReadFile(filepath.Join(root, "Dockerfile"))
	if !strings.Contains(string(own), "@sha256:") {
		t.Errorf("own Dockerfile not pinned:\n%s", own)
	}
}

// A repository checked out beneath a directory that happens to be named
// vendor or node_modules is still scanned: only directories below the scan
// root count.
func TestGetFiles_VendorAboveRootStillScanned(t *testing.T) {
	root := filepath.Join(t.TempDir(), "node_modules", "repo")
	writeTree(t, root, map[string]string{".github/workflows/ci.yml": vendoredUnpinnedWorkflow})
	got, err := GetFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Errorf("want the repo's own workflow, got %v", got)
	}
}
