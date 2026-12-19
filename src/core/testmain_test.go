package core

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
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
	installNetworkGuard()
	code := m.Run()
	if reqs := unstubbedRequests(); len(reqs) > 0 && code == 0 {
		fmt.Fprintf(os.Stderr, "FAIL: unstubbed network request in test: %s\n", strings.Join(reqs, ", "))
		code = 1
	}
	os.Exit(code)
}

var (
	guardMu       sync.Mutex
	guardRequests []string
)

// guardTransport fails every request. helmIndexFetch swallows fetch errors
// into warnings, so it also records them for TestMain to fail the run.
type guardTransport struct{}

func (guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	guardMu.Lock()
	guardRequests = append(guardRequests, req.URL.Redacted())
	guardMu.Unlock()
	return nil, fmt.Errorf("unstubbed network request in test: %s %s", req.Method, req.URL.Redacted())
}

// installNetworkGuard makes the default helm index client fail loudly. Tests
// that need a client assign helmHTTPClient themselves and restore it after.
func installNetworkGuard() {
	helmHTTPClient = func() *http.Client { return newHelmClient(guardTransport{}) }
}

func unstubbedRequests() []string {
	guardMu.Lock()
	defer guardMu.Unlock()
	return append([]string(nil), guardRequests...)
}

// takeUnstubbedRequests returns and clears the recorded requests, for the test
// that proves the guard works.
func takeUnstubbedRequests() []string {
	guardMu.Lock()
	defer guardMu.Unlock()
	r := guardRequests
	guardRequests = nil
	return r
}
