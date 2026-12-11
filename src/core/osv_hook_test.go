package core

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const pkgTagSHA = "4444444444444444444444444444444444444444"

// osvFake serves OSV and the GitHub tag lookup for hook tests. commit maps a
// commit to advisory IDs, pkg maps "Ecosystem/name" to IDs for a package query,
// refs maps an advisory ID to the URLs it references.
type osvFake struct {
	commit, pkg map[string][]string
	refs        map[string][]string
	failBatch   bool
	queries     atomic.Int32 // /v1/query
	batches     atomic.Int32 // /v1/querybatch
	vulns       atomic.Int32 // /v1/vulns/<id>
}

func (o *osvFake) serve(t *testing.T) {
	t.Helper()
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/query":
			o.queries.Add(1)
			var q struct{ Commit string }
			_ = json.NewDecoder(r.Body).Decode(&q)
			writeVulns(w, o.commit[q.Commit])
		case r.URL.Path == "/v1/querybatch":
			o.batches.Add(1)
			if o.failBatch {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			var b struct {
				Queries []struct {
					Package struct{ Name, Ecosystem string }
				}
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			results := make([]map[string]any, len(b.Queries))
			for i, q := range b.Queries {
				vs := []map[string]string{}
				for _, id := range o.pkg[q.Package.Ecosystem+"/"+q.Package.Name] {
					vs = append(vs, map[string]string{"id": id})
				}
				results[i] = map[string]any{"vulns": vs}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		case strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			o.vulns.Add(1)
			id := strings.TrimPrefix(r.URL.Path, "/v1/vulns/")
			refs := []map[string]string{}
			for _, u := range o.refs[id] {
				refs = append(refs, map[string]string{"url": u})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "references": refs})
		case strings.Contains(r.URL.Path, "/git/ref"):
			_, _ = w.Write([]byte(`{"object":{"type":"commit","sha":"` + pkgTagSHA + `"}}`))
		default:
			http.NotFound(w, r)
		}
	})
}

func writeVulns(w http.ResponseWriter, ids []string) {
	vs := []map[string]string{}
	for _, id := range ids {
		vs = append(vs, map[string]string{"id": id})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"vulns": vs})
}

func daysOf(p *uint) uint {
	if p == nil {
		return 999
	}
	return *p
}

func TestPreCommitDaysUsesThePackageWhenTheCommitHasNoAdvisory(t *testing.T) {
	o := &osvFake{
		pkg:  map[string][]string{"PyPI/black": {"GHSA-black"}},
		refs: map[string][]string{"GHSA-black": {"https://github.com/psf/black/security/advisories/GHSA-black"}},
	}
	o.serve(t)
	thirty := uint(30)
	got := preCommitDays("https://github.com/psf/black", "23.1.0", "", "", &thirty)
	if daysOf(got) != 0 {
		t.Fatalf("an advisory on the package at the hook's version must lift the cooldown, got %d", daysOf(got))
	}
	if o.batches.Load() != 1 {
		t.Fatalf("all package candidates must go in one batch request, got %d", o.batches.Load())
	}
}

func TestPreCommitDaysIgnoresAPackageThatOnlySharesTheName(t *testing.T) {
	o := &osvFake{
		pkg:  map[string][]string{"PyPI/black": {"GHSA-other"}},
		refs: map[string][]string{"GHSA-other": {"https://github.com/someone-else/black/security/advisories/x"}},
	}
	o.serve(t)
	thirty := uint(30)
	if got := preCommitDays("https://github.com/psf/black", "23.1.0", "", "", &thirty); daysOf(got) != 30 {
		t.Fatalf("an advisory for a different project with the same name must not lift the cooldown, got %d", daysOf(got))
	}
}

func TestPreCommitDaysMirrorReposNeedNoOwnerMatch(t *testing.T) {
	o := &osvFake{
		pkg:  map[string][]string{"npm/eslint": {"GHSA-eslint"}},
		refs: map[string][]string{"GHSA-eslint": {"https://github.com/eslint/eslint/security/advisories/x"}},
	}
	o.serve(t)
	thirty := uint(30)
	got := preCommitDays("https://github.com/pre-commit/mirrors-eslint", "v8.0.0", "", "", &thirty)
	if daysOf(got) != 0 {
		t.Fatalf("a mirrors-* repo republishes the package, so its advisory applies: got %d", daysOf(got))
	}
	if o.vulns.Load() != 0 {
		t.Fatalf("a mirror's package needs no owner check, but %d advisory records were fetched", o.vulns.Load())
	}
}

func TestPreCommitDaysCommitHitSkipsThePackageLookup(t *testing.T) {
	o := &osvFake{commit: map[string][]string{pkgTagSHA: {"GHSA-commit"}}}
	o.serve(t)
	thirty := uint(30)
	if got := preCommitDays("https://github.com/psf/black", "23.1.0", "", "", &thirty); daysOf(got) != 0 {
		t.Fatalf("got %d", daysOf(got))
	}
	if o.batches.Load() != 0 {
		t.Fatalf("the commit already answered, no package request is needed (got %d)", o.batches.Load())
	}
}

func TestPreCommitDaysNeedsAVersionForThePackageLookup(t *testing.T) {
	o := &osvFake{pkg: map[string][]string{"PyPI/black": {"GHSA-black"}}, refs: map[string][]string{"GHSA-black": {"https://github.com/psf/black/x"}}}
	o.serve(t)
	thirty := uint(30)
	sha := strings.Repeat("a", 40)
	if got := preCommitDays("https://github.com/psf/black", sha, "", "", &thirty); daysOf(got) != 30 || o.batches.Load() != 0 {
		t.Fatalf("a bare SHA names no version: days=%d batches=%d", daysOf(got), o.batches.Load())
	}
	// the "# frozen: 23.1.0" comment supplies it
	if got := preCommitDays("https://github.com/psf/black", sha, "23.1.0", "", &thirty); daysOf(got) != 0 {
		t.Fatalf("the frozen tag must supply the version: got %d", daysOf(got))
	}
}

func TestPreCommitDaysLookupFailureKeepsTheCooldown(t *testing.T) {
	o := &osvFake{failBatch: true}
	o.serve(t)
	thirty := uint(30)
	if got := preCommitDays("https://github.com/psf/black", "23.1.0", "", "", &thirty); daysOf(got) != 30 {
		t.Fatalf("a failed lookup must keep the normal cooldown, got %d", daysOf(got))
	}
}

func TestHookDaysForModulesNeverQueriesPackages(t *testing.T) {
	o := &osvFake{pkg: map[string][]string{"PyPI/terraform-aws-vpc": {"GHSA-x"}}, refs: map[string][]string{"GHSA-x": {"https://github.com/terraform-aws-modules/x"}}}
	o.serve(t)
	thirty := uint(30)
	if got := hookDays("https://github.com/terraform-aws-modules/terraform-aws-vpc", "v5.0.0", "", &thirty); daysOf(got) != 30 || o.batches.Load() != 0 {
		t.Fatalf("modules keep the commit-only lookup: days=%d batches=%d", daysOf(got), o.batches.Load())
	}
}

func TestHookPackages(t *testing.T) {
	names := func(owner, repo string) []string {
		var out []string
		for _, p := range hookPackages(owner, repo) {
			out = append(out, p.ecosystem+"/"+p.name)
		}
		return out
	}
	has := func(list []string, want string) bool {
		for _, s := range list {
			if s == want {
				return true
			}
		}
		return false
	}
	if got := names("astral-sh", "ruff-pre-commit"); !has(got, "PyPI/ruff") || !has(got, "PyPI/ruff-pre-commit") {
		t.Errorf("ruff-pre-commit: %v", got)
	}
	if got := names("pre-commit", "mirrors-eslint"); got[0] != "PyPI/eslint" || !has(got, "npm/eslint") {
		t.Errorf("mirrors-eslint must try the mirrored name first: %v", got)
	}
	if got := names("pre-commit", "pre-commit-hooks"); has(got, "PyPI/hooks") || !has(got, "PyPI/pre-commit-hooks") {
		t.Errorf("pre-commit-hooks must not be shortened to 'hooks': %v", got)
	}
	if got := names("golangci", "golangci-lint"); !has(got, "Go/github.com/golangci/golangci-lint") {
		t.Errorf("a Go module candidate is expected: %v", got)
	}
}

func TestAuditKnownAdvisoryOnAHookUsesThePackage(t *testing.T) {
	o := &osvFake{
		pkg:  map[string][]string{"PyPI/black": {"GHSA-black"}},
		refs: map[string][]string{"GHSA-black": {"https://github.com/psf/black/x"}},
	}
	o.serve(t)
	res := checkKnownAdvisory(dep{source: SourcePreCommit, owner: "psf", repo: "black", pinnedSHA: strings.Repeat("b", 40), pinnedTag: "23.1.0"})
	if res.outcome != checkFail || !strings.Contains(res.detail, "GHSA-black") {
		t.Fatalf("a hook pinned at a version with a package advisory is a RISK: %+v", res)
	}
}
