package core

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	helmIndexMaxBytes  = 64 << 20
	helmIndexMaxHops   = 5
	helmIndexTimeout   = 30 * time.Second
	helmIndexUserAgent = "ghat"
)

var helmIndexDigestRe = regexp.MustCompile(`^(?:sha256:)?([0-9a-f]{64})$`)

type helmIndexEntry struct {
	Version string `yaml:"version"`
	Digest  string `yaml:"digest"`
	Created string `yaml:"created"`
}

type helmIndex struct {
	Entries map[string][]helmIndexEntry `yaml:"entries"`
}

// Find returns the digest ("sha256:<hex>") and creation time of an exact
// chart version. ok is false when absent or when the entry has no valid digest.
func (i *helmIndex) Find(chart, version string) (digest string, created time.Time, ok bool) {
	if i == nil || version == "" {
		return "", time.Time{}, false
	}
	for _, e := range i.Entries[chart] {
		if e.Version != version {
			continue
		}
		m := helmIndexDigestRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(e.Digest)))
		if m == nil {
			return "", time.Time{}, false
		}
		created, _ = time.Parse(time.RFC3339, e.Created)
		return "sha256:" + m[1], created, true
	}
	return "", time.Time{}, false
}

// Has reports whether the index lists this exact chart version at all, with or
// without a usable digest. Find is false for a listed version whose digest is
// missing or invalid; Has tells that apart from a version that is absent.
func (i *helmIndex) Has(chart, version string) bool {
	if i == nil || version == "" {
		return false
	}
	for _, e := range i.Entries[chart] {
		if e.Version == version {
			return true
		}
	}
	return false
}

func newHelmClient(rt http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:   helmIndexTimeout,
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to non-https URL %s", req.URL.Redacted())
			}
			if len(via) > helmIndexMaxHops {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// helmHTTPClient builds the client used for index fetches; tests replace it.
var helmHTTPClient = func() *http.Client { return newHelmClient(nil) }

// helmIndexFetch downloads and parses <repository>/index.yaml.
var helmIndexFetch = func(repository string) (*helmIndex, error) {
	if !helmLockRepoOK(repository) {
		return nil, errors.New("refusing repository: must be an https URL without credentials")
	}
	u, err := url.Parse(strings.TrimRight(repository, "/") + "/index.yaml")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", helmIndexUserAgent)
	resp, err := helmHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", u.Redacted(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: status %d", u.Redacted(), resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, helmIndexMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", u.Redacted(), err)
	}
	if len(body) > helmIndexMaxBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", u.Redacted(), helmIndexMaxBytes)
	}
	idx := &helmIndex{}
	if err := yaml.Unmarshal(body, idx); err != nil {
		return nil, fmt.Errorf("parse %s: %w", u.Redacted(), err)
	}
	return idx, nil
}
