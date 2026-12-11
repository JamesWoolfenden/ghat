package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/rs/zerolog/log"
)

const (
	osvQueryURL = "https://api.osv.dev/v1/query"
	osvBatchURL = "https://api.osv.dev/v1/querybatch"
	osvVulnURL  = "https://api.osv.dev/v1/vulns/"
)

// actionAdvisories asks OSV which advisories affect the given version of a
// GitHub Action. It returns advisory IDs (GHSA-..., CVE-...). Refs that are
// not versions (empty, branch names) are not queried: OSV matches on version.
func actionAdvisories(action, ref string) ([]string, error) {
	version := strings.TrimPrefix(strings.TrimSpace(ref), "v")
	if version == "" || version[0] < '0' || version[0] > '9' {
		return nil, nil
	}

	return osvQuery(map[string]any{
		"version": version,
		"package": map[string]string{"name": ownerRepo(action), "ecosystem": "GitHub Actions"},
	})
}

// pseudoVersionRe matches the trailing timestamp-and-commit of a Go
// pseudo-version, e.g. 0.0.0-20240101000000-abcdef123456.
var pseudoVersionRe = regexp.MustCompile(`-\d{14}-[0-9a-f]{12}$`)

// goModuleAdvisories asks OSV which advisories affect a version of a Go module.
// Pseudo-versions and empty versions name no release, so they are not queried.
func goModuleAdvisories(module, version string) ([]string, error) {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" || v[0] < '0' || v[0] > '9' || pseudoVersionRe.MatchString(v) {
		return nil, nil
	}
	return osvQuery(map[string]any{
		"version": v,
		"package": map[string]string{"name": module, "ecosystem": "Go"},
	})
}

// providerDays returns the cooldown for a Terraform provider's update. A
// provider is published as a Go module, github.com/<namespace>/terraform-
// provider-<type> by convention, and that is where OSV files its advisories. A
// known advisory on the exact pinned version lifts the cooldown. A constraint
// such as "~> 5.0" does not say which version is installed, so it keeps the
// cooldown, as does any lookup failure.
func providerDays(namespace, providerType, current string, days *uint) *uint {
	if days == nil || *days == 0 || namespace == "" || providerType == "" {
		return days
	}
	version := strings.TrimSpace(current)
	if version == "" || hasVersionConstraint(version) {
		return days
	}
	module := "github.com/" + namespace + "/terraform-provider-" + providerType
	ids, err := goModuleAdvisories(module, version)
	if err != nil {
		log.Debug().Err(err).Str("provider", namespace+"/"+providerType).Msg("advisory lookup failed, keeping --stable cooldown")
		return days
	}
	if len(ids) == 0 {
		return days
	}
	log.Warn().Msgf("provider %s/%s %s is affected by %s: bypassing the --stable cooldown to take the latest release",
		namespace, providerType, version, strings.Join(ids, ", "))
	zero := uint(0)
	return &zero
}

// commitAdvisories asks OSV which advisories affect a git commit. OSV matches
// commits against the affected ranges of advisories for the repositories that
// carry them, which suits pre-commit hooks: they have no package ecosystem.
func commitAdvisories(sha string) ([]string, error) {
	if !commitHashRe.MatchString(sha) || len(sha) != 40 {
		return nil, nil
	}
	return osvQuery(map[string]any{"commit": sha})
}

// osvDo sends one request to OSV and decodes the JSON reply into out.
func osvDo(req *http.Request, out any) error {
	req.Header.Set("User-Agent", "ghat")
	resp, err := _httpClient.Load().Do(req)
	if err != nil {
		return fmt.Errorf("osv: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("osv: unexpected status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out); err != nil {
		return fmt.Errorf("osv: %w", err)
	}
	return nil
}

// osvPost posts a JSON body to an OSV endpoint.
func osvPost(endpoint string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("osv: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	return osvDo(req, out)
}

// osvQuery posts a query to OSV and returns the advisory IDs it matches.
func osvQuery(query map[string]any) ([]string, error) {
	var out struct {
		Vulns []struct {
			ID string `json:"id"`
		} `json:"vulns"`
	}
	if err := osvPost(osvQueryURL, query, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Vulns))
	for _, v := range out.Vulns {
		ids = append(ids, v.ID)
	}
	return ids, nil
}

// osvBatch runs several queries in one request. The result at index i holds
// the advisory IDs for queries[i].
func osvBatch(queries []map[string]any) ([][]string, error) {
	var out struct {
		Results []struct {
			Vulns []struct {
				ID string `json:"id"`
			} `json:"vulns"`
		} `json:"results"`
	}
	if err := osvPost(osvBatchURL, map[string]any{"queries": queries}, &out); err != nil {
		return nil, err
	}
	if len(out.Results) != len(queries) {
		return nil, fmt.Errorf("osv: %d results for %d queries", len(out.Results), len(queries))
	}
	res := make([][]string, len(queries))
	for i, r := range out.Results {
		for _, v := range r.Vulns {
			res[i] = append(res[i], v.ID)
		}
	}
	return res, nil
}

// effectiveDays returns the cooldown to apply to an action's update. A security
// fix is not delayed: when the currently pinned version has a known advisory
// the cooldown is lifted (0 = latest release) and the reason is logged. Lookup
// failures never block an update; the normal cooldown simply applies.
func effectiveDays(action, pinnedRef string, days *uint) *uint {
	if days == nil || *days == 0 {
		return days
	}
	ids, err := actionAdvisories(action, pinnedRef)
	if err != nil {
		log.Debug().Err(err).Str("action", action).Msg("advisory lookup failed, keeping --stable cooldown")
		return days
	}
	if len(ids) == 0 {
		return days
	}
	log.Warn().Msgf("%s@%s is affected by %s: bypassing the --stable cooldown to take the latest release",
		action, pinnedRef, strings.Join(ids, ", "))
	zero := uint(0)
	return &zero
}

// hookPackage is a package a hook repository may also be published as.
type hookPackage struct {
	ecosystem, name string
	// anyOwner: the name matches by construction (a mirrors-* repo republishes
	// someone else's package under its own version numbers; a Go module path
	// carries the owner), so the advisory need not point back at the hook owner.
	anyOwner bool
}

// hookPackages lists the packages a hook repository is likely published as.
func hookPackages(owner, repo string) []hookPackage {
	base := strings.ToLower(repo)
	type cand struct {
		name     string
		anyOwner bool
	}
	cands := []cand{{base, false}}
	if t, ok := strings.CutPrefix(base, "mirrors-"); ok && t != "" {
		cands = []cand{{t, true}, {base, false}}
	}
	for _, sfx := range []string{"-pre-commit", "-precommit"} {
		if t, ok := strings.CutSuffix(base, sfx); ok && t != "" {
			cands = append(cands, cand{t, false})
		}
	}
	var out []hookPackage
	seen := map[string]bool{}
	for _, c := range cands {
		for _, eco := range []string{"PyPI", "npm"} {
			if key := eco + "/" + c.name; !seen[key] {
				seen[key] = true
				out = append(out, hookPackage{eco, c.name, c.anyOwner})
			}
		}
	}
	return append(out, hookPackage{"Go", "github.com/" + owner + "/" + repo, true})
}

// maxVerifiedAdvisories bounds the extra lookups made to confirm that package
// advisories belong to the hook's owner.
const maxVerifiedAdvisories = 10

// vulnMentionsOwner reports whether an OSV record points at a repository owned
// by owner, in its references or its affected git ranges. It guards against a
// package that merely shares a name with the hook. A failed lookup is false.
func vulnMentionsOwner(id, owner string) bool {
	req, err := http.NewRequest(http.MethodGet, osvVulnURL+url.PathEscape(id), nil)
	if err != nil {
		return false
	}
	var v struct {
		References []struct {
			URL string `json:"url"`
		} `json:"references"`
		Affected []struct {
			Ranges []struct {
				Repo string `json:"repo"`
			} `json:"ranges"`
		} `json:"affected"`
	}
	if osvDo(req, &v) != nil {
		return false
	}
	needle := "github.com/" + strings.ToLower(owner) + "/"
	for _, r := range v.References {
		if strings.Contains(strings.ToLower(r.URL), needle) {
			return true
		}
	}
	for _, a := range v.Affected {
		for _, r := range a.Ranges {
			if strings.Contains(strings.ToLower(r.Repo), needle) {
				return true
			}
		}
	}
	return false
}

// packageAdvisories asks OSV about the package a hook repository is probably
// published as, at the version its tag names. The commit lookup only sees
// advisories that carry git ranges for the hook's own repository, so one filed
// only under PyPI, npm or Go for the same project is missed by it.
func packageAdvisories(owner, repo, version string) ([]string, error) {
	ver := strings.TrimPrefix(version, "v")
	if ver == "" || ver[0] < '0' || ver[0] > '9' {
		return nil, nil
	}
	pkgs := hookPackages(owner, repo)
	queries := make([]map[string]any, len(pkgs))
	for i, p := range pkgs {
		v := ver
		if p.ecosystem == "Go" {
			v = "v" + ver
		}
		queries[i] = map[string]any{"version": v, "package": map[string]string{"name": p.name, "ecosystem": p.ecosystem}}
	}
	results, err := osvBatch(queries)
	if err != nil {
		return nil, err
	}
	for i, ids := range results {
		if len(ids) == 0 {
			continue
		}
		if !pkgs[i].anyOwner {
			var kept []string
			for _, id := range ids[:min(len(ids), maxVerifiedAdvisories)] {
				if vulnMentionsOwner(id, owner) {
					kept = append(kept, id)
				}
			}
			ids = kept
		}
		if len(ids) > 0 {
			return ids, nil
		}
	}
	return nil, nil
}

// hookAdvisories finds advisories for a hook: by commit first, then, when
// viaPackage is set and the commit lookup found nothing, by the package the
// repository is published as at the given version. Either lookup failing is
// not an error while the other succeeded.
func hookAdvisories(action, version, sha string, viaPackage bool) ([]string, error) {
	var ids []string
	var commitErr error
	if sha != "" {
		ids, commitErr = commitAdvisories(sha)
		if len(ids) > 0 || !viaPackage {
			return ids, commitErr
		}
	}
	if !viaPackage {
		return nil, nil
	}
	parts := ownerRepoParts(action)
	if parts[0] == "" || parts[1] == "" {
		return nil, commitErr
	}
	ids, err := packageAdvisories(parts[0], parts[1], version)
	if err != nil && sha != "" && commitErr == nil {
		return nil, nil // the commit lookup worked and found nothing; keep that answer
	}
	return ids, err
}

// hookDays returns the cooldown for a pre-commit hook's update. Like
// effectiveDays, a known advisory on the currently pinned commit lifts the
// cooldown so the fix is not delayed. rev is the hook's current rev: a full SHA
// is looked up directly, a tag on GitHub is resolved to its SHA first. Anything
// else (a non-GitHub tag, a lookup failure) keeps the normal cooldown.
func hookDays(repo, rev, token string, days *uint) *uint {
	return hookDaysFor(repo, rev, "", token, days, false)
}

// preCommitDays is hookDays for a pre-commit hook: it also asks OSV about the
// package the hook repository is published as, at the version its tag names.
// tag is the "# frozen: vX" comment when rev is already a SHA.
func preCommitDays(repo, rev, tag, token string, days *uint) *uint {
	return hookDaysFor(repo, rev, tag, token, days, true)
}

func hookDaysFor(repo, rev, tag, token string, days *uint, viaPackage bool) *uint {
	if days == nil || *days == 0 {
		return days
	}
	action, onGitHub := strings.CutPrefix(repo, GitHubPrefix)
	action = strings.TrimSuffix(action, ".git")
	isSHA := len(rev) == 40 && commitHashRe.MatchString(rev)

	sha, version := "", tag
	if isSHA {
		sha = rev
	} else {
		version = rev
		if onGitHub && rev != "" {
			if resolved, err := resolveTagSHA(action, rev, token); err != nil {
				log.Debug().Err(err).Str("repo", repo).Msg("cannot resolve hook rev")
			} else {
				sha = resolved
			}
		}
	}
	if sha == "" && (!viaPackage || !onGitHub || version == "") {
		return days
	}

	ids, err := hookAdvisories(action, version, sha, viaPackage && onGitHub)
	if err != nil {
		log.Debug().Err(err).Str("repo", repo).Msg("advisory lookup failed, keeping --stable cooldown")
		return days
	}
	if len(ids) == 0 {
		return days
	}
	log.Warn().Msgf("%s@%s is affected by %s: bypassing the --stable cooldown to take the latest release",
		repo, rev, strings.Join(ids, ", "))
	zero := uint(0)
	return &zero
}

// isFullSHA reports whether s is a full 40-character commit hash.
func isFullSHA(s string) bool {
	return len(s) == 40 && commitHashRe.MatchString(s)
}

// resolveModuleRef fills in the commit a Terraform module's tag points at, so
// the advisory check can look it up. A SHA ref needs no resolving; a failed
// lookup leaves refSHA empty and the check skips.
func resolveModuleRef(d dep, token string) dep {
	if d.source != SourceTerraform || d.tfProvider || d.ref == "" || isFullSHA(d.ref) {
		return d
	}
	if sha, err := resolveTagSHA(d.owner+"/"+d.repo, d.ref, token); err == nil {
		d.refSHA = sha
	}
	return d
}

// checkKnownAdvisory flags a dependency pinned to a version or commit that OSV
// lists as affected by an advisory. GitHub Actions and Go modules are looked up
// by version, pre-commit hooks by the commit ghat pinned them to.
func checkKnownAdvisory(d dep) checkResult {
	var (
		ids []string
		err error
	)
	switch d.source {
	case SourceGHA:
		if d.pinnedTag == "" {
			return checkResult{"known-advisory", checkSkip, "no version to look up"}
		}
		ids, err = actionAdvisories(d.owner+"/"+d.repo, d.pinnedTag)
	case SourceGo:
		if d.version == "" {
			return checkResult{"known-advisory", checkSkip, "no version to look up"}
		}
		ids, err = goModuleAdvisories(d.label, d.version)
	case SourceTerraform:
		if d.tfProvider {
			if d.version == "" {
				return checkResult{"known-advisory", checkSkip, "no version to look up"}
			}
			ids, err = goModuleAdvisories("github.com/"+d.owner+"/"+d.repo, d.version)
			break
		}
		sha := d.refSHA
		if isFullSHA(d.ref) {
			sha = d.ref
		}
		if sha == "" {
			return checkResult{"known-advisory", checkSkip, "no pinned ref to look up"}
		}
		ids, err = commitAdvisories(sha)
	case SourcePreCommit:
		if d.pinnedSHA == "" {
			return checkResult{"known-advisory", checkSkip, "no pinned commit to look up"}
		}
		ids, err = hookAdvisories(d.owner+"/"+d.repo, d.pinnedTag, d.pinnedSHA, true)
	default:
		return checkResult{"known-advisory", checkSkip, "not a GitHub Action, Go module, Terraform dependency or pre-commit hook"}
	}
	if err != nil {
		return checkResult{"known-advisory", checkSkip, "lookup failed"}
	}
	if len(ids) > 0 {
		return checkResult{"known-advisory", checkFail, strings.Join(ids, ", ")}
	}
	return checkResult{"known-advisory", checkPass, ""}
}
