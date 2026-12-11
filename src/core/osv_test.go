package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func osvServer(t *testing.T, vulns string, hits *int) {
	t.Helper()
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		*hits++
		var q struct {
			Package struct{ Name, Ecosystem string }
			Version string
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Package.Ecosystem != "GitHub Actions" || q.Package.Name != "actions/checkout" || q.Version != "4.0.0" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(vulns))
	})
}

func TestActionAdvisories(t *testing.T) {
	hits := 0
	osvServer(t, `{"vulns":[{"id":"GHSA-xxxx-yyyy-zzzz","summary":"bad"}]}`, &hits)

	ids, err := actionAdvisories("actions/checkout", "v4.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "GHSA-xxxx-yyyy-zzzz" {
		t.Fatalf("ids = %v", ids)
	}

	ids, err = actionAdvisories("actions/checkout", "v3.0.0")
	if err != nil || len(ids) != 0 {
		t.Fatalf("unaffected version: ids=%v err=%v", ids, err)
	}
}

func TestActionAdvisoriesErrorsAreReturned(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) })
	if _, err := actionAdvisories("actions/checkout", "v4.0.0"); err == nil {
		t.Fatal("expected error on 500")
	}
}

func TestActionAdvisoriesSkipsUnversionedRefs(t *testing.T) {
	hits := 0
	osvServer(t, `{"vulns":[{"id":"X"}]}`, &hits)
	for _, ref := range []string{"", "main", "master"} {
		ids, err := actionAdvisories("actions/checkout", ref)
		if err != nil || len(ids) != 0 {
			t.Fatalf("ref %q: ids=%v err=%v", ref, ids, err)
		}
	}
	if hits != 0 {
		t.Fatalf("OSV queried %d times for non-version refs", hits)
	}
}

func TestEffectiveDays(t *testing.T) {
	hits := 0
	osvServer(t, `{"vulns":[{"id":"GHSA-aaaa-bbbb-cccc"}]}`, &hits)
	seven := uint(7)

	if got := effectiveDays("actions/checkout", "v4.0.0", &seven); got == nil || *got != 0 {
		t.Fatalf("affected pin should lift the cooldown, got %v", got)
	}
	if got := effectiveDays("actions/checkout", "v3.0.0", &seven); got == nil || *got != 7 {
		t.Fatalf("unaffected pin should keep the cooldown, got %v", got)
	}
	zero := uint(0)
	before := hits
	if got := effectiveDays("actions/checkout", "v4.0.0", &zero); *got != 0 || hits != before {
		t.Fatal("no cooldown means no lookup")
	}
	if got := effectiveDays("actions/checkout", "v4.0.0", nil); got != nil {
		t.Fatal("nil days must stay nil")
	}
}

func TestEffectiveDaysKeepsCooldownWhenOSVDown(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) })
	seven := uint(7)
	if got := effectiveDays("actions/checkout", "v4.0.0", &seven); *got != 7 {
		t.Fatalf("got %d, want 7", *got)
	}
}

func TestCheckKnownAdvisory(t *testing.T) {
	hits := 0
	osvServer(t, `{"vulns":[{"id":"GHSA-aaaa-bbbb-cccc"}]}`, &hits)
	gha := dep{source: SourceGHA, owner: "actions", repo: "checkout", pinnedTag: "v4.0.0"}

	if c := checkKnownAdvisory(gha); c.outcome != checkFail || c.detail != "GHSA-aaaa-bbbb-cccc" {
		t.Fatalf("affected pin: %+v", c)
	}
	if got := bucket([]checkResult{checkKnownAdvisory(gha)}); got != "RISK" {
		t.Fatalf("bucket = %s, want RISK", got)
	}
	gha.pinnedTag = "v3.0.0"
	if c := checkKnownAdvisory(gha); c.outcome != checkPass {
		t.Fatalf("unaffected pin: %+v", c)
	}
	gha.pinnedTag = ""
	if c := checkKnownAdvisory(gha); c.outcome != checkSkip {
		t.Fatalf("no tag should skip: %+v", c)
	}
	if c := checkKnownAdvisory(dep{source: SourceGo, pinnedTag: "v4.0.0"}); c.outcome != checkSkip {
		t.Fatalf("non-action should skip: %+v", c)
	}
}

const hookSHA = "0123456789abcdef0123456789abcdef01234567"

// osvCommitServer answers commit queries: only hookSHA is affected.
func osvCommitServer(t *testing.T, hits *int) {
	t.Helper()
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		*hits++
		var q struct{ Commit string }
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Commit != hookSHA {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"vulns":[{"id":"GHSA-hook-hook-hook"}]}`))
	})
}

func TestCommitAdvisories(t *testing.T) {
	hits := 0
	osvCommitServer(t, &hits)

	ids, err := commitAdvisories(hookSHA)
	if err != nil || len(ids) != 1 || ids[0] != "GHSA-hook-hook-hook" {
		t.Fatalf("affected commit: ids=%v err=%v", ids, err)
	}
	if ids, err = commitAdvisories(strings.Repeat("a", 40)); err != nil || len(ids) != 0 {
		t.Fatalf("unaffected commit: ids=%v err=%v", ids, err)
	}
	hits = 0
	for _, bad := range []string{"", "v1.2.3", "abc1234"} {
		if ids, err = commitAdvisories(bad); err != nil || len(ids) != 0 {
			t.Fatalf("%q: ids=%v err=%v", bad, ids, err)
		}
	}
	if hits != 0 {
		t.Fatalf("OSV queried %d times for non-SHA input", hits)
	}
}

func TestHookDays(t *testing.T) {
	hits := 0
	osvCommitServer(t, &hits)
	week := uint(7)
	repo := "https://gitlab.example.com/org/hook"

	if got := hookDays(repo, hookSHA, "", &week); got == nil || *got != 0 {
		t.Fatalf("advisory on pinned SHA must lift the cooldown, got %v", got)
	}
	if got := hookDays(repo, strings.Repeat("a", 40), "", &week); got == nil || *got != 7 {
		t.Fatalf("unaffected SHA must keep the cooldown, got %v", got)
	}
	// A tag on a non-GitHub host cannot be resolved cheaply: keep the cooldown.
	hits = 0
	if got := hookDays(repo, "v1.2.3", "", &week); got == nil || *got != 7 {
		t.Fatalf("non-GitHub tag must keep the cooldown, got %v", got)
	}
	if hits != 0 {
		t.Fatalf("OSV queried %d times for an unresolvable tag", hits)
	}
	if got := hookDays(repo, hookSHA, "", nil); got != nil {
		t.Fatalf("no --stable must stay nil, got %v", got)
	}
	zero := uint(0)
	if got := hookDays(repo, hookSHA, "", &zero); got == nil || *got != 0 {
		t.Fatalf("--stable 0 must stay 0, got %v", got)
	}
}

func TestHookDaysKeepsCooldownWhenOSVDown(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) })
	week := uint(7)
	if got := hookDays("https://gitlab.example.com/org/hook", hookSHA, "", &week); got == nil || *got != 7 {
		t.Fatalf("OSV failure must keep the cooldown, got %v", got)
	}
}

func TestCheckKnownAdvisoryHook(t *testing.T) {
	hits := 0
	osvCommitServer(t, &hits)
	hook := dep{source: SourcePreCommit, owner: "org", repo: "hook", pinnedSHA: hookSHA}

	if c := checkKnownAdvisory(hook); c.outcome != checkFail || c.detail != "GHSA-hook-hook-hook" {
		t.Fatalf("affected hook: %+v", c)
	}
	if got := bucket([]checkResult{checkKnownAdvisory(hook)}); got != "RISK" {
		t.Fatalf("bucket = %s, want RISK", got)
	}
	hook.pinnedSHA = strings.Repeat("a", 40)
	if c := checkKnownAdvisory(hook); c.outcome != checkPass {
		t.Fatalf("unaffected hook: %+v", c)
	}
	hook.pinnedSHA = ""
	if c := checkKnownAdvisory(hook); c.outcome != checkSkip {
		t.Fatalf("unpinned hook should skip: %+v", c)
	}
}

// osvGoServer answers Go module queries: only example.com/mod 1.2.3 is affected.
func osvGoServer(t *testing.T, hits *int) {
	t.Helper()
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		*hits++
		var q struct {
			Package struct{ Name, Ecosystem string }
			Version string
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Package.Ecosystem != "Go" || q.Package.Name != "example.com/mod" || q.Version != "1.2.3" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"vulns":[{"id":"GO-2026-0001"}]}`))
	})
}

func TestGoModuleAdvisories(t *testing.T) {
	hits := 0
	osvGoServer(t, &hits)

	ids, err := goModuleAdvisories("example.com/mod", "v1.2.3")
	if err != nil || len(ids) != 1 || ids[0] != "GO-2026-0001" {
		t.Fatalf("affected version: ids=%v err=%v", ids, err)
	}
	if ids, err = goModuleAdvisories("example.com/mod", "v1.2.4"); err != nil || len(ids) != 0 {
		t.Fatalf("unaffected version: ids=%v err=%v", ids, err)
	}
	hits = 0
	for _, v := range []string{"", "v0.0.0-20240101000000-abcdef123456"} {
		if ids, err = goModuleAdvisories("example.com/mod", v); err != nil || len(ids) != 0 {
			t.Fatalf("%q: ids=%v err=%v", v, ids, err)
		}
	}
	if hits != 0 {
		t.Fatalf("OSV queried %d times for versions that name no release", hits)
	}
}

func TestCheckKnownAdvisoryGo(t *testing.T) {
	hits := 0
	osvGoServer(t, &hits)
	d := dep{source: SourceGo, label: "example.com/mod", version: "v1.2.3"}

	if c := checkKnownAdvisory(d); c.outcome != checkFail || c.detail != "GO-2026-0001" {
		t.Fatalf("affected module: %+v", c)
	}
	if got := bucket([]checkResult{checkKnownAdvisory(d)}); got != "RISK" {
		t.Fatalf("bucket = %s, want RISK", got)
	}
	d.version = "v1.2.4"
	if c := checkKnownAdvisory(d); c.outcome != checkPass {
		t.Fatalf("unaffected module: %+v", c)
	}
	d.version = ""
	if c := checkKnownAdvisory(d); c.outcome != checkSkip {
		t.Fatalf("no version should skip: %+v", c)
	}
}

func TestProviderDays(t *testing.T) {
	hits := 0
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/query" {
			http.NotFound(w, r)
			return
		}
		hits++
		var q struct {
			Package struct{ Name, Ecosystem string }
			Version string
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Package.Ecosystem == "Go" && q.Package.Name == "github.com/hashicorp/terraform-provider-aws" && q.Version == "5.1.0" {
			_, _ = w.Write([]byte(`{"vulns":[{"id":"GO-2026-0002"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	week := uint(7)

	if got := providerDays("hashicorp", "aws", "5.1.0", &week); got == nil || *got != 0 {
		t.Fatalf("advisory on the pinned version must lift the cooldown, got %v", got)
	}
	if got := providerDays("hashicorp", "aws", "5.2.0", &week); got == nil || *got != 7 {
		t.Fatalf("unaffected version must keep the cooldown, got %v", got)
	}
	hits = 0
	for _, cur := range []string{"", "~> 5.0", ">= 5.1.0"} {
		if got := providerDays("hashicorp", "aws", cur, &week); got == nil || *got != 7 {
			t.Fatalf("%q names no installed version: want the cooldown kept, got %v", cur, got)
		}
	}
	if hits != 0 {
		t.Fatalf("OSV queried %d times for versions that name no release", hits)
	}
	if got := providerDays("hashicorp", "aws", "5.1.0", nil); got != nil {
		t.Fatalf("no --stable must stay nil, got %v", got)
	}
}

func TestProviderLatestLiftsCooldownForAffectedVersion(t *testing.T) {
	day := func(n int) string {
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/query":
			var q struct{ Version string }
			_ = json.NewDecoder(r.Body).Decode(&q)
			if q.Version == "5.0.0" {
				_, _ = w.Write([]byte(`{"vulns":[{"id":"GO-2026-0003"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/v2/providers/hashicorp/aws":
			_, _ = fmt.Fprintf(w, `{"included":[
			 {"attributes":{"version":"5.0.0","published-at":%q}},
			 {"attributes":{"version":"5.1.0","published-at":%q}},
			 {"attributes":{"version":"5.2.0","published-at":%q}}]}`, day(90), day(10), day(1))
		case "/v1/providers/hashicorp/aws/versions":
			_, _ = w.Write([]byte(`{"versions":[{"version":"5.2.0"}]}`))
		default:
			http.NotFound(w, r)
		}
	})
	week := uint(7)
	f := &Flags{Days: &week}

	got, err := f.providerLatest("hashicorp", "aws", "5.1.0")
	if err != nil || got != "5.1.0" {
		t.Fatalf("unaffected pin: want the cooldown (5.1.0), got %q err=%v", got, err)
	}
	got, err = f.providerLatest("hashicorp", "aws", "5.0.0")
	if err != nil || got != "5.2.0" {
		t.Fatalf("affected pin: want the newest release (5.2.0) despite the cooldown, got %q err=%v", got, err)
	}
}

func TestGithubModuleLatestLiftsCooldownForAffectedVersion(t *testing.T) {
	cooldownAPI(t) // v1.0.0 60d, v1.1.0 10d, v1.2.0 1d old
	osvHits := 0
	osvOver := func(base http.HandlerFunc) {
		fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/v1/query":
				osvHits++
				var q struct{ Commit string }
				_ = json.NewDecoder(r.Body).Decode(&q)
				if q.Commit == "sha100" || q.Commit == hookSHA {
					_, _ = w.Write([]byte(`{"vulns":[{"id":"GHSA-mod-mod-mod"}]}`))
					return
				}
				_, _ = w.Write([]byte(`{}`))
			case strings.HasSuffix(r.URL.Path, "/git/ref/tags/v1.0.0"), strings.HasSuffix(r.URL.Path, "/git/refs/tags/v1.0.0"):
				_, _ = w.Write([]byte(`{"object":{"type":"commit","sha":"` + hookSHA + `"}}`))
			default:
				base(w, r)
			}
		})
	}
	// Re-serve the cooldown fixtures behind the OSV and tag-resolution routes.
	age := map[string]int{"sha100": 60, "sha110": 10, "sha120": 1}
	osvOver(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/owner/repo/tags":
			_, _ = fmt.Fprint(w, `[{"name":"v1.2.0","commit":{"sha":"sha120"}},{"name":"v1.1.0","commit":{"sha":"sha110"}},{"name":"v1.0.0","commit":{"sha":"sha100"}}]`)
		case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/commits/"):
			d, ok := age[strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/commits/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			when := time.Now().Add(-time.Duration(d) * 24 * time.Hour).UTC().Format(time.RFC3339)
			_, _ = fmt.Fprintf(w, `{"commit":{"committer":{"date":%q}}}`, when)
		default:
			http.NotFound(w, r)
		}
	})
	three := uint(3)
	f := &Flags{Days: &three}

	_, tag, err := f.getGithubLatestHashFor("github.com/owner/repo.git", "v1.1.0")
	if err != nil || tag != "v1.1.0" {
		t.Fatalf("unaffected: want the cooldown (v1.1.0), got %q err=%v", tag, err)
	}
	_, tag, err = f.getGithubLatestHashFor("github.com/owner/repo.git", "v1.0.0")
	if err != nil || tag != "v1.2.0" {
		t.Fatalf("affected: want the newest tag (v1.2.0) despite the cooldown, got %q err=%v", tag, err)
	}
	_, tag, err = f.GetGithubLatestHash("github.com/owner/repo.git")
	if err != nil || tag != "v1.1.0" {
		t.Fatalf("GetGithubLatestHash keeps the cooldown, got %q err=%v", tag, err)
	}
}

func TestCollectTerraformDeps(t *testing.T) {
	dir := t.TempDir()
	tf := filepath.Join(dir, "main.tf")
	src := `
terraform {
  required_providers {
    aws    = { source = "hashicorp/aws", version = "5.1.0" }
    random = { source = "hashicorp/random", version = "~> 3.0" }
    null   = { source = "registry.terraform.io/hashicorp/null", version = "3.2.1" }
  }
}

module "pinned" {
  source = "git::https://github.com/org/pinned.git?ref=0123456789abcdef0123456789abcdef01234567"
}

module "tagged" {
  source = "git::https://github.com/org/tagged.git//sub?ref=v1.2.3&depth=1"
}

module "floating" {
  source = "github.com/org/floating"
}

module "registry" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.0.0"
}
`
	if err := os.WriteFile(tf, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	deps := (&Flags{Entries: []string{tf}}).collectTerraformDeps()

	byLabel := map[string]dep{}
	for _, d := range deps {
		byLabel[d.label] = d
	}
	if d, ok := byLabel["provider hashicorp/aws@5.1.0"]; !ok || !d.tfProvider || d.repo != "terraform-provider-aws" || d.version != "5.1.0" {
		t.Errorf("exact provider: %+v", d)
	}
	if _, ok := byLabel["provider hashicorp/null@3.2.1"]; !ok {
		t.Errorf("registry-hosted provider missing: %v", deps)
	}
	for label := range byLabel {
		if strings.Contains(label, "random") {
			t.Errorf("a constraint names no installed version, must not be a dep: %s", label)
		}
	}
	var pinned, tagged, floating dep
	for _, d := range deps {
		switch d.repo {
		case "pinned":
			pinned = d
		case "tagged":
			tagged = d
		case "floating":
			floating = d
		}
	}
	if pinned.ref != "0123456789abcdef0123456789abcdef01234567" || tagged.ref != "v1.2.3" || floating.ref != "" {
		t.Errorf("refs: pinned=%q tagged=%q floating=%q", pinned.ref, tagged.ref, floating.ref)
	}
	if len(deps) != 5 {
		t.Errorf("want 2 providers + 3 GitHub modules (registry module skipped as before), got %d: %v", len(deps), deps)
	}
}

func TestCheckKnownAdvisoryTerraformProvider(t *testing.T) {
	hits := 0
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		var q struct {
			Package struct{ Name, Ecosystem string }
			Version string
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		if q.Package.Ecosystem == "Go" && q.Package.Name == "github.com/hashicorp/terraform-provider-aws" && q.Version == "5.1.0" {
			_, _ = w.Write([]byte(`{"vulns":[{"id":"GO-2026-0009"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	d := dep{source: SourceTerraform, owner: "hashicorp", repo: "terraform-provider-aws", version: "5.1.0", tfProvider: true}

	if c := checkKnownAdvisory(d); c.outcome != checkFail || c.detail != "GO-2026-0009" {
		t.Fatalf("affected provider: %+v", c)
	}
	if got := bucket([]checkResult{checkKnownAdvisory(d)}); got != "RISK" {
		t.Fatalf("bucket = %s, want RISK", got)
	}
	d.version = "5.2.0"
	if c := checkKnownAdvisory(d); c.outcome != checkPass {
		t.Fatalf("unaffected provider: %+v", c)
	}
	d.version = ""
	if c := checkKnownAdvisory(d); c.outcome != checkSkip {
		t.Fatalf("no version should skip: %+v", c)
	}
}

func TestCheckKnownAdvisoryTerraformModule(t *testing.T) {
	hits := 0
	osvCommitServer(t, &hits)

	d := dep{source: SourceTerraform, owner: "org", repo: "mod", ref: hookSHA}
	if c := checkKnownAdvisory(d); c.outcome != checkFail || c.detail != "GHSA-hook-hook-hook" {
		t.Fatalf("module pinned to an affected SHA: %+v", c)
	}
	d.ref = strings.Repeat("a", 40)
	if c := checkKnownAdvisory(d); c.outcome != checkPass {
		t.Fatalf("module pinned to an unaffected SHA: %+v", c)
	}
	hits = 0
	for _, ref := range []string{"", "v1.2.3"} { // unresolved tag and floating source
		d.ref = ref
		if c := checkKnownAdvisory(d); c.outcome != checkSkip {
			t.Fatalf("ref %q with no resolved SHA should skip: %+v", ref, c)
		}
	}
	if hits != 0 {
		t.Fatalf("OSV queried %d times with nothing to look up", hits)
	}
}

func TestResolveModuleRef(t *testing.T) {
	fakeGitHub(t, upstreamAPI)
	d := dep{source: SourceTerraform, owner: "actions", repo: "checkout", ref: "v4.2.2"}

	if got := resolveModuleRef(d, ""); got.refSHA != upstreamSHA {
		t.Fatalf("tag must resolve to its commit, got %q", got.refSHA)
	}
	d.ref = hookSHA
	if got := resolveModuleRef(d, ""); got.refSHA != "" {
		t.Fatalf("a SHA needs no resolving, got %q", got.refSHA)
	}
	d.ref = "v9.9.9"
	if got := resolveModuleRef(d, ""); got.refSHA != "" {
		t.Fatalf("an unknown tag must leave refSHA empty, got %q", got.refSHA)
	}
	p := dep{source: SourceTerraform, tfProvider: true, ref: "v4.2.2"}
	if got := resolveModuleRef(p, ""); got.refSHA != "" {
		t.Fatalf("providers are not resolved, got %q", got.refSHA)
	}
}

const sampleLock = `# This file is maintained automatically by "terraform init".
provider "registry.terraform.io/hashicorp/aws" {
  version     = "5.31.0"
  constraints = "~> 5.0"
  hashes = [
    "h1:abc=",
    "zh:def",
  ]
}

provider "registry.terraform.io/hashicorp/random" {
  version     = "3.6.0"
  constraints = "~> 3.0"
  hashes      = ["h1:xyz="]
}
`

func TestLockedProviderVersions(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, ".terraform.lock.hcl")
	if err := os.WriteFile(lock, []byte(sampleLock), 0o600); err != nil {
		t.Fatal(err)
	}
	got := lockedProviderVersions(lock)
	if got["hashicorp/aws"] != "5.31.0" || got["hashicorp/random"] != "3.6.0" || len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	if got := lockedProviderVersions(filepath.Join(dir, "missing.hcl")); len(got) != 0 {
		t.Fatalf("a missing lock file must give an empty map, got %v", got)
	}
	bad := filepath.Join(dir, "bad.hcl")
	if err := os.WriteFile(bad, []byte("provider {{{ not hcl"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lockedProviderVersions(bad); len(got) != 0 {
		t.Fatalf("an unparseable lock file must give an empty map, got %v", got)
	}
}

func TestCollectTerraformDepsUsesLockFile(t *testing.T) {
	dir := t.TempDir()
	tf := filepath.Join(dir, "main.tf")
	src := `terraform {
  required_providers {
    aws    = { source = "hashicorp/aws", version = "~> 5.0" }
    random = { source = "hashicorp/random", version = "3.5.0" }
    null   = { source = "hashicorp/null", version = "~> 3.0" }
  }
}
`
	if err := os.WriteFile(tf, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &Flags{Entries: []string{tf}}

	// No lock file: only the exact pin names a version.
	if deps := f.collectTerraformDeps(); len(deps) != 1 || deps[0].version != "3.5.0" {
		t.Fatalf("without a lock file: %+v", deps)
	}

	if err := os.WriteFile(filepath.Join(dir, ".terraform.lock.hcl"), []byte(sampleLock), 0o600); err != nil {
		t.Fatal(err)
	}
	versions := map[string]string{}
	for _, d := range f.collectTerraformDeps() {
		versions[d.owner+"/"+d.repo] = d.version
	}
	if versions["hashicorp/terraform-provider-aws"] != "5.31.0" {
		t.Errorf("a constraint must resolve through the lock file, got %v", versions)
	}
	if versions["hashicorp/terraform-provider-random"] != "3.6.0" {
		t.Errorf("the locked version is what is installed, so it wins over the pin, got %v", versions)
	}
	if _, ok := versions["hashicorp/terraform-provider-null"]; ok {
		t.Errorf("a constraint with no lock entry names no version, got %v", versions)
	}
}

func TestInstalledProviderVersion(t *testing.T) {
	p := &ProviderInfo{Namespace: "hashicorp", Type: "aws", CurrentVersion: "~> 5.0"}
	if got := installedProviderVersion(map[string]string{"hashicorp/aws": "5.31.0"}, p); got != "5.31.0" {
		t.Fatalf("the lock file wins, got %q", got)
	}
	if got := installedProviderVersion(map[string]string{"hashicorp/random": "3.6.0"}, p); got != "~> 5.0" {
		t.Fatalf("no lock entry falls back to the file's own version, got %q", got)
	}
	if got := installedProviderVersion(nil, p); got != "~> 5.0" {
		t.Fatalf("no lock file falls back to the file's own version, got %q", got)
	}
}

func TestUpdateProviderUsesLockFileForAdvisoryBypass(t *testing.T) {
	day := func(n int) string {
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/query":
			var q struct{ Version string }
			_ = json.NewDecoder(r.Body).Decode(&q)
			if q.Version == "5.0.0" { // only the locked version is affected
				_, _ = w.Write([]byte(`{"vulns":[{"id":"GO-2026-0010"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/v2/providers/hashicorp/aws":
			_, _ = fmt.Fprintf(w, `{"included":[
			 {"attributes":{"version":"5.0.0","published-at":%q}},
			 {"attributes":{"version":"5.1.0","published-at":%q}},
			 {"attributes":{"version":"5.2.0","published-at":%q}}]}`, day(90), day(10), day(1))
		case "/v1/providers/hashicorp/aws/versions":
			_, _ = w.Write([]byte(`{"versions":[{"version":"5.0.0"},{"version":"5.1.0"},{"version":"5.2.0"}]}`))
		default:
			http.NotFound(w, r)
		}
	})
	const tf = "terraform {\n  required_providers {\n    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"~> 5.0\"\n    }\n  }\n}\n"
	lock := "provider \"registry.terraform.io/hashicorp/aws\" {\n  version     = \"5.0.0\"\n  constraints = \"~> 5.0\"\n}\n"
	week := uint(7)

	run := func(withLock bool) string {
		dir := t.TempDir()
		file := filepath.Join(dir, "main.tf")
		if err := os.WriteFile(file, []byte(tf), 0o600); err != nil {
			t.Fatal(err)
		}
		if withLock {
			if err := os.WriteFile(filepath.Join(dir, ".terraform.lock.hcl"), []byte(lock), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := (&Flags{Days: &week}).UpdateProvider(file); err != nil {
			t.Fatal(err)
		}
		out, _ := os.ReadFile(file)
		return string(out)
	}

	if out := run(true); !strings.Contains(out, `"5.2.0"`) {
		t.Fatalf("an advisory on the locked 5.0.0 must lift the cooldown and take 5.2.0:\n%s", out)
	}
	if out := run(false); !strings.Contains(out, `"5.1.0"`) {
		t.Fatalf("with no lock file the constraint names no version, so the cooldown holds (5.1.0):\n%s", out)
	}
}
