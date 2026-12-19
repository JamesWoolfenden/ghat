package core

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// HelmLockFile is the lock file path, relative to the scan root.
const HelmLockFile = ".ghat/helm.lock.yml"

var helmLockDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// HelmLockEntry pins one classic-repository chart version to its digest.
type HelmLockEntry struct {
	Repository string `yaml:"repository"`
	Chart      string `yaml:"chart"`
	Version    string `yaml:"version"`
	Digest     string `yaml:"digest"`
}

// HelmLock is the in-memory lock file.
type HelmLock struct {
	Charts []HelmLockEntry `yaml:"charts"`
	dirty  bool
}

func normalizeHelmRepo(repository string) string {
	r := strings.TrimRight(repository, "/")
	u, err := url.Parse(r)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return r
	}
	// Lowercase scheme and host only; the path is case-sensitive.
	rest := strings.TrimPrefix(r, r[:strings.Index(r, "://")+3])
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		return strings.ToLower(u.Scheme) + "://" + strings.ToLower(rest[:i]) + rest[i:]
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(rest)
}

func helmLockRepoOK(repository string) bool {
	u, err := url.Parse(repository)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return false
	}
	return u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.Contains(repository, "#")
}

func helmLockEligible(ref HelmChartRef) bool {
	return !ref.IsOCI && !ref.IsRange && !ref.Suppressed && !ref.Insecure &&
		ref.Version != "" && helmLockRepoOK(ref.Repository) && !ref.IsDigestPinned
}

func (e HelmLockEntry) key() string {
	return normalizeHelmRepo(e.Repository) + "\x00" + e.Chart + "\x00" + e.Version
}

// LoadHelmLock reads root/HelmLockFile. A missing file gives an empty lock.
func LoadHelmLock(root string) (*HelmLock, error) {
	path := filepath.Join(root, filepath.FromSlash(HelmLockFile))
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &HelmLock{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	l := &HelmLock{}
	if err := yaml.Unmarshal(data, l); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, e := range l.Charts {
		if !helmLockDigestRe.MatchString(e.Digest) {
			return nil, fmt.Errorf("%s: invalid digest %q for %s %s", path, e.Digest, e.Chart, e.Version)
		}
		// A merge conflict resolved by keeping both sides leaves two digests for
		// one key; Lookup would silently take the first.
		if seen[e.key()] {
			return nil, fmt.Errorf("%s: duplicate entry for chart %s version %s; keep one and delete the other", path, e.Chart, e.Version)
		}
		seen[e.key()] = true
	}
	l.dirty = false
	return l, nil
}

// Lookup finds the entry for a repository, chart and version.
func (l *HelmLock) Lookup(repository, chart, version string) (HelmLockEntry, bool) {
	want := HelmLockEntry{Repository: repository, Chart: chart, Version: version}.key()
	for _, e := range l.Charts {
		if e.key() == want {
			return e, true
		}
	}
	return HelmLockEntry{}, false
}

// Set replaces the entry with the same key or appends a new one.
func (l *HelmLock) Set(e HelmLockEntry) {
	e.Repository = normalizeHelmRepo(e.Repository)
	for i, old := range l.Charts {
		if old.key() == e.key() {
			l.Charts[i] = e
			l.dirty = true
			return
		}
	}
	l.Charts = append(l.Charts, e)
	l.dirty = true
}

// Render returns the lock file bytes: sorted by key, LF endings.
func (l *HelmLock) Render() ([]byte, error) {
	out := &HelmLock{Charts: append([]HelmLockEntry{}, l.Charts...)}
	sort.SliceStable(out.Charts, func(i, j int) bool { return out.Charts[i].key() < out.Charts[j].key() })
	data, err := yaml.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("render helm lock: %w", err)
	}
	return append([]byte("# Managed by ghat. Pins classic Helm repository charts by digest.\n"), data...), nil
}
