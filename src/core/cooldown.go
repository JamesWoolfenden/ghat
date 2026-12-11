package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/rs/zerolog/log"
	"golang.org/x/mod/semver"
)

// maxCooldownLookups bounds the commit-date requests spent finding a tag that
// is old enough.
const maxCooldownLookups = 10

// GetLatestTagBefore returns the newest tag whose commit is at least days old.
// With days == 0 it is GetLatestTag. When no date can be found for a candidate
// it errors rather than falling back to the newest tag: a cooldown that fails
// open is no cooldown.
func GetLatestTagBefore(action, gitHubToken string, days uint) (interface{}, error) {
	if days == 0 {
		return GetLatestTag(action, gitHubToken)
	}
	tagged, err := listTags(action, gitHubToken)
	if err != nil {
		return nil, err
	}

	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	remaining := append([]interface{}(nil), tagged...)

	for lookups := 0; len(remaining) > 0 && lookups < maxCooldownLookups; lookups++ {
		i := pickLatestTag(remaining)
		tag, _ := remaining[i].(map[string]any)
		commit, _ := tag["commit"].(map[string]any)
		sha, _ := commit["sha"].(string)
		name, _ := tag["name"].(string)
		if sha == "" {
			return nil, fmt.Errorf("tag %s of %s has no commit sha", name, action)
		}

		when, err := commitDate(action, sha, gitHubToken)
		if err != nil {
			return nil, fmt.Errorf("cannot date %s@%s, so not applying it: %w", action, name, err)
		}
		if !when.After(cutoff) {
			return tag, nil
		}
		remaining = append(remaining[:i], remaining[i+1:]...)
	}
	return nil, fmt.Errorf("no tag of %s is older than %d days", action, days)
}

func commitDate(action, sha, gitHubToken string) (time.Time, error) {
	body, err := GetGithubBody(gitHubToken, "https://api.github.com/repos/"+action+"/commits/"+sha)
	if err != nil {
		return time.Time{}, err
	}
	m, _ := body.(map[string]any)
	commit, _ := m["commit"].(map[string]any)
	committer, _ := commit["committer"].(map[string]any)
	date, _ := committer["date"].(string)
	if date == "" {
		return time.Time{}, fmt.Errorf("no commit date in response")
	}
	return time.Parse(time.RFC3339, date)
}

// latestTag is GetLatestTag, honouring the --stable cooldown when set.
func (f *Flags) latestTag(action string) (interface{}, error) {
	return latestTagDays(action, f.GitHubToken, f.Days)
}

// latestTagDays is latestTag with the cooldown given explicitly, so a caller
// can lift it for one dependency (a security fix) without touching the flags.
func latestTagDays(action, token string, days *uint) (interface{}, error) {
	if days == nil {
		return GetLatestTag(action, token)
	}
	return GetLatestTagBefore(action, token, *days)
}

// providerVersionsURL serves every version of a provider with its publish date
// (the v1 versions endpoint has no dates).
const providerVersionsURL = "https://registry.terraform.io/v2/providers/%s/%s?include=provider-versions"

// getLatestProviderVersionBefore returns the highest stable provider version
// published at least days ago. days == 0 is the plain latest.
func getLatestProviderVersionBefore(namespace, providerType string, days uint) (string, error) {
	if days == 0 {
		return getLatestProviderVersion(namespace, providerType)
	}
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf(providerVersionsURL, namespace, providerType), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ghat")
	resp, err := _httpClient.Load().Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to query registry: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("registry returned status %d", resp.StatusCode)
	}

	var doc struct {
		Included []struct {
			Attributes struct {
				Version     string `json:"version"`
				PublishedAt string `json:"published-at"`
			} `json:"attributes"`
		} `json:"included"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&doc); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}

	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	best := ""
	for _, v := range doc.Included {
		sv := "v" + strings.TrimPrefix(v.Attributes.Version, "v")
		if !semver.IsValid(sv) || semver.Prerelease(sv) != "" {
			continue
		}
		when, err := time.Parse(time.RFC3339, v.Attributes.PublishedAt)
		if err != nil || when.After(cutoff) {
			continue // too new, or no usable date: never pin what we cannot date
		}
		if best == "" || semver.Compare(sv, best) > 0 {
			best = sv
		}
	}
	if best == "" {
		return "", fmt.Errorf("no stable version of %s/%s is older than %d days", namespace, providerType, days)
	}
	return strings.TrimPrefix(best, "v"), nil
}

// imageCreatedFunc reports when an image tag was built. A variable so tests can
// avoid a registry.
var imageCreatedFunc = func(ref ImageReference, tag string) (time.Time, error) {
	img, err := name.NewTag(ref.Registry + "/" + ref.Repository + ":" + tag)
	if err != nil {
		return time.Time{}, err
	}
	i, err := remote.Image(img, remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil {
		return time.Time{}, err
	}
	cfg, err := i.ConfigFile()
	if err != nil {
		return time.Time{}, err
	}
	return cfg.Created.Time, nil
}

// pickTagBefore returns the highest semver tag, among tags, whose image is at
// least days old, or "" when none qualifies or a date cannot be found.
func pickTagBefore(ref ImageReference, tags []string, days uint) string {
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	remaining := make([]interface{}, 0, len(tags))
	for _, t := range tags {
		remaining = append(remaining, map[string]interface{}{"name": t})
	}
	for lookups := 0; len(remaining) > 0 && lookups < maxCooldownLookups; lookups++ {
		i := pickLatestTag(remaining)
		tag := remaining[i].(map[string]interface{})["name"].(string)
		when, err := imageCreatedFunc(ref, tag)
		if err != nil || when.IsZero() {
			log.Warn().Err(err).Str("image", ref.Repository).Str("tag", tag).Msg("cannot date image, not applying --stable cooldown to it")
			return ""
		}
		if !when.After(cutoff) {
			return tag
		}
		remaining = append(remaining[:i], remaining[i+1:]...)
	}
	return ""
}

// providerLatest is getLatestProviderVersion, honouring the --stable cooldown.
// current is the version the file pins now: a known advisory on it lifts the
// cooldown so the fix is not delayed.
func (f *Flags) providerLatest(namespace, providerType, current string) (string, error) {
	days := providerDays(namespace, providerType, current, f.Days)
	if days == nil {
		return getLatestProviderVersion(namespace, providerType)
	}
	return getLatestProviderVersionBefore(namespace, providerType, *days)
}
