package core

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestMain removes every GIT_* variable from the test process environment.
//
// Git exports GIT_DIR, GIT_INDEX_FILE and friends to its hooks. When the suite
// runs from a pre-commit hook those variables leak into the git commands the
// tests start, so a test that runs `git init`, `git commit` or `git tag` in a
// temp directory acts on the repository being committed instead: it rewrites
// its config (core.bare = true), empties a worktree's index and creates tags
// and commits there. Tests that need a GIT_* variable set it themselves.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(k), "GIT_") {
			if err := os.Unsetenv(k); err != nil {
				fmt.Fprintf(os.Stderr, "unsetting %s: %v\n", k, err)
				os.Exit(1)
			}
		}
	}
	os.Exit(m.Run())
}
