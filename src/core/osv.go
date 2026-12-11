package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/rs/zerolog/log"
)

const osvQueryURL = "https://api.osv.dev/v1/query"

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

// osvQuery posts a query to OSV and returns the advisory IDs it matches.
func osvQuery(query map[string]any) ([]string, error) {
	payload, err := json.Marshal(query)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodPost, osvQueryURL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("osv: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ghat")

	resp, err := _httpClient.Load().Do(req)
	if err != nil {
		return nil, fmt.Errorf("osv: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("osv: unexpected status %d", resp.StatusCode)
	}

	var out struct {
		Vulns []struct {
			ID string `json:"id"`
		} `json:"vulns"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("osv: %w", err)
	}

	ids := make([]string, 0, len(out.Vulns))
	for _, v := range out.Vulns {
		ids = append(ids, v.ID)
	}
	return ids, nil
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

// hookDays returns the cooldown for a pre-commit hook's update. Like
// effectiveDays, a known advisory on the currently pinned commit lifts the
// cooldown so the fix is not delayed. rev is the hook's current rev: a full SHA
// is looked up directly, a tag on GitHub is resolved to its SHA first. Anything
// else (a non-GitHub tag, a lookup failure) keeps the normal cooldown.
func hookDays(repo, rev, token string, days *uint) *uint {
	if days == nil || *days == 0 {
		return days
	}
	sha := rev
	if len(sha) != 40 || !commitHashRe.MatchString(sha) {
		action, ok := strings.CutPrefix(repo, GitHubPrefix)
		if !ok || rev == "" {
			return days
		}
		resolved, err := resolveTagSHA(strings.TrimSuffix(action, ".git"), rev, token)
		if err != nil {
			log.Debug().Err(err).Str("repo", repo).Msg("cannot resolve hook rev, keeping --stable cooldown")
			return days
		}
		sha = resolved
	}
	ids, err := commitAdvisories(sha)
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
		ids, err = commitAdvisories(d.pinnedSHA)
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
