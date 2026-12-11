package core

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// tagServer resolves org/a v1.0.0 and org/b v2.0.0 to commits; every other tag
// is a 404, so a module pinned to one fails to update.
func tagServer(t *testing.T) {
	t.Helper()
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/a/git/ref/tags/v1.0.0":
			_, _ = fmt.Fprintf(w, `{"object":{"type":"commit","sha":%q}}`, shaA)
		case "/repos/org/b/git/ref/tags/v2.0.0":
			_, _ = fmt.Fprintf(w, `{"object":{"type":"commit","sha":%q}}`, shaB)
		default:
			http.NotFound(w, r)
		}
	})
}

func updateModuleFile(t *testing.T, src string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "main.tf")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&Flags{}).UpdateModule(file); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestUpdateModuleCommentsEveryModule(t *testing.T) {
	tagServer(t)
	out := updateModuleFile(t, `module "a" {
  source = "git::https://github.com/org/a.git?ref=v1.0.0"
}

module "b" {
  source = "git::https://github.com/org/b.git?ref=v2.0.0"
}
`)
	wantA := `source = "git::https://github.com/org/a.git?ref=` + shaA + `" #v1.0.0`
	wantB := `source = "git::https://github.com/org/b.git?ref=` + shaB + `" #v2.0.0`
	if !strings.Contains(out, wantA) {
		t.Errorf("the first module lost its version comment:\n%s", out)
	}
	if !strings.Contains(out, wantB) {
		t.Errorf("the second module has no version comment:\n%s", out)
	}
}

func TestUpdateModuleFailingLastModuleKeepsEarlierComments(t *testing.T) {
	tagServer(t)
	out := updateModuleFile(t, `module "a" {
  source = "git::https://github.com/org/a.git?ref=v1.0.0"
}

module "b" {
  source = "git::https://github.com/org/b.git?ref=v2.0.0"
}

module "broken" {
  source = "git::https://github.com/org/missing.git?ref=v9.9.9"
}
`)
	if !strings.Contains(out, `?ref=`+shaA+`" #v1.0.0`) || !strings.Contains(out, `?ref=`+shaB+`" #v2.0.0`) {
		t.Errorf("a module that fails to resolve must not wipe the comments of the others:\n%s", out)
	}
	if !strings.Contains(out, `source = "git::https://github.com/org/missing.git?ref=v9.9.9"`) {
		t.Errorf("the failed module must be left exactly as written:\n%s", out)
	}
}

func TestUpdateModuleOnlyRewritesSourceLines(t *testing.T) {
	tagServer(t)
	// The pinned value also appears in a comment and in another attribute: only
	// the source line may become "source = ... #version".
	out := updateModuleFile(t, `module "a" {
  source = "git::https://github.com/org/a.git?ref=v1.0.0"
  note   = "git::https://github.com/org/a.git?ref=`+shaA+`"
}
`)
	if !strings.Contains(out, `note   = "git::https://github.com/org/a.git?ref=`+shaA+`"`) {
		t.Errorf("a non-source attribute was rewritten:\n%s", out)
	}
	if strings.Count(out, "#v1.0.0") != 1 {
		t.Errorf("want exactly one version comment, on the source line:\n%s", out)
	}
}
