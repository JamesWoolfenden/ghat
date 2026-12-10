package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

	payload, err := json.Marshal(map[string]any{
		"version": version,
		"package": map[string]string{"name": ownerRepo(action), "ecosystem": "GitHub Actions"},
	})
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

// checkKnownAdvisory flags an Action pinned to a version that OSV lists as
// affected by an advisory. Only GitHub Actions are covered for now.
func checkKnownAdvisory(d dep) checkResult {
	if d.source != SourceGHA {
		return checkResult{"known-advisory", checkSkip, "not a GitHub Action"}
	}
	if d.pinnedTag == "" {
		return checkResult{"known-advisory", checkSkip, "no version to look up"}
	}
	ids, err := actionAdvisories(d.owner+"/"+d.repo, d.pinnedTag)
	if err != nil {
		return checkResult{"known-advisory", checkSkip, "lookup failed"}
	}
	if len(ids) > 0 {
		return checkResult{"known-advisory", checkFail, strings.Join(ids, ", ")}
	}
	return checkResult{"known-advisory", checkPass, ""}
}
