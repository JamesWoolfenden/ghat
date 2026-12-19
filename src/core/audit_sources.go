package core

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"
)

// defaultRegistryHosts are the public package hosts a lockfile or index
// setting may point at without being flagged.
var defaultRegistryHosts = []string{"registry.npmjs.org", "registry.yarnpkg.com", "pypi.org", "files.pythonhosted.org"}

// sourceFinding is a dependency whose source is somewhere unexpected. A lockfile
// pins what is installed, not where it comes from: changing a resolved URL and
// its integrity hash together still passes `npm ci`.
type sourceFinding struct {
	File string
	Msg  string
	Risk bool // false = informational (e.g. a replace to a path inside the repo)
}

func (s sourceFinding) String() string {
	tag := "info"
	if s.Risk {
		tag = "RISK"
	}
	return fmt.Sprintf("[%s] %s: %s", tag, s.File, s.Msg)
}

var (
	// bareRepoSpecRe is npm's "user/repo" GitHub shorthand.
	bareRepoSpecRe = regexp.MustCompile(`^[\w.-]+/[\w.-]+(#.*)?$`)
	indexOptRe     = regexp.MustCompile(`^\s*(--index-url|--extra-index-url|--find-links|-i|-f)[\s=]+(\S+)`)
	npmRegistryRe  = regexp.MustCompile(`^\s*(?:@[\w.-]+:)?registry\s*=\s*(\S+)`)
)

func allowedHostSet(extra []string) map[string]bool {
	set := map[string]bool{}
	for _, h := range append(append([]string{}, defaultRegistryHosts...), extra...) {
		h = strings.TrimSpace(h)
		if u, err := url.Parse(h); err == nil && u.Host != "" {
			h = u.Host
		}
		if h != "" {
			set[strings.ToLower(h)] = true
		}
	}
	return set
}

// hostOf returns the host of a URL-ish string, or "" when it has none.
func hostOf(raw string) string {
	raw = strings.TrimPrefix(raw, "git+")
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// findDependencySources inspects one manifest or lockfile. It is pure: the
// caller supplies the path (for its base name) and the bytes.
func findDependencySources(path string, body []byte, allowed map[string]bool) []sourceFinding {
	switch base := filepath.Base(path); {
	case base == "package-lock.json":
		return lockResolved(path, body, allowed)
	case base == "package.json":
		return packageSpecs(path, body)
	case base == "go.mod":
		return goReplaces(path, body)
	case base == ".npmrc":
		return lineMatches(path, body, npmRegistryRe, 1, allowed, "registry")
	case strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
		return lineMatches(path, body, indexOptRe, 2, allowed, "package index")
	}
	return nil
}

// lockResolved flags package-lock.json entries whose resolved URL is not on an
// allowed host. Hits are grouped per host so one swapped registry is one line.
func lockResolved(path string, body []byte, allowed map[string]bool) []sourceFinding {
	var lock struct {
		Packages     map[string]struct{ Resolved string } `json:"packages"`
		Dependencies map[string]json.RawMessage           `json:"dependencies"`
	}
	if json.Unmarshal(body, &lock) != nil {
		return nil
	}
	counts := map[string]int{}
	note := func(resolved string) {
		if resolved == "" {
			return
		}
		h := hostOf(resolved)
		if h == "" {
			h = "(" + strings.SplitN(resolved, ":", 2)[0] + ":)"
		}
		if !allowed[h] {
			counts[h]++
		}
	}
	for _, p := range lock.Packages {
		note(p.Resolved)
	}
	var walk func(deps map[string]json.RawMessage)
	walk = func(deps map[string]json.RawMessage) { // lockfileVersion 1
		for _, raw := range deps {
			var d struct {
				Resolved     string                     `json:"resolved"`
				Dependencies map[string]json.RawMessage `json:"dependencies"`
			}
			if json.Unmarshal(raw, &d) != nil {
				continue
			}
			note(d.Resolved)
			walk(d.Dependencies)
		}
	}
	walk(lock.Dependencies)

	hosts := make([]string, 0, len(counts))
	for h := range counts {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	var out []sourceFinding
	for _, h := range hosts {
		out = append(out, sourceFinding{path, fmt.Sprintf("%d package(s) resolve from %s, not an allowed registry", counts[h], h), true})
	}
	return out
}

// packageSpecs flags dependency specs that bypass the registry.
func packageSpecs(path string, body []byte) []sourceFinding {
	var pkg map[string]json.RawMessage
	if json.Unmarshal(body, &pkg) != nil {
		return nil
	}
	var out []sourceFinding
	for _, section := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
		var deps map[string]string
		if raw, ok := pkg[section]; !ok || json.Unmarshal(raw, &deps) != nil {
			continue
		}
		names := make([]string, 0, len(deps))
		for n := range deps {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			spec := strings.TrimSpace(deps[n])
			switch {
			case strings.HasPrefix(spec, "file:"), strings.HasPrefix(spec, "link:"):
				out = append(out, sourceFinding{path, fmt.Sprintf("%s %q is a local path (%s)", section, n, spec), false})
			case strings.HasPrefix(spec, "git:"), strings.HasPrefix(spec, "git+"), strings.HasPrefix(spec, "github:"),
				strings.HasPrefix(spec, "http:"), strings.HasPrefix(spec, "https:"), bareRepoSpecRe.MatchString(spec):
				out = append(out, sourceFinding{path, fmt.Sprintf("%s %q installs from outside the registry (%s)", section, n, spec), true})
			}
		}
	}
	return out
}

// goReplaces flags replace directives in go.mod.
func goReplaces(path string, body []byte) []sourceFinding {
	mf, err := modfile.Parse(path, body, nil)
	if err != nil {
		return nil
	}
	var out []sourceFinding
	for _, r := range mf.Replace {
		old := r.Old.Path
		if r.Old.Version != "" {
			old += "@" + r.Old.Version
		}
		if modfile.IsDirectoryPath(r.New.Path) {
			out = append(out, sourceFinding{path, fmt.Sprintf("replace %s => %s (local path)", old, r.New.Path), false})
			continue
		}
		out = append(out, sourceFinding{path, fmt.Sprintf("replace %s => %s %s (a different module)", old, r.New.Path, r.New.Version), true})
	}
	return out
}

// lineMatches flags registry/index settings whose host is not allowed.
func lineMatches(path string, body []byte, re *regexp.Regexp, group int, allowed map[string]bool, what string) []sourceFinding {
	var out []sourceFinding
	for i, line := range strings.Split(string(body), "\n") {
		m := re.FindStringSubmatch(strings.TrimSpace(strings.TrimSuffix(line, "\r")))
		if m == nil {
			continue
		}
		h := hostOf(m[group])
		if h == "" || allowed[h] {
			continue
		}
		out = append(out, sourceFinding{path, fmt.Sprintf("line %d: %s %s is not an allowed host", i+1, what, m[group]), true})
	}
	return out
}

// scanDependencySources walks the files audit already collected.
func (f *Flags) scanDependencySources() []sourceFinding {
	allowed := allowedHostSet(f.AllowedRegistries)
	var out []sourceFinding
	var lock *HelmLock
	lockLoaded, lockBad := false, false
	for _, file := range f.Entries {
		if f.File == "" && IsVendoredPath(f.Directory, file) {
			continue
		}
		base := filepath.Base(file)
		lower := strings.ToLower(base)
		// Chart.yaml is matched through the .yaml extension and confirmed by IsHelmFile.
		helmCandidate := strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".tf")
		manifest := base == "package-lock.json" || base == "package.json" || base == "go.mod" || base == ".npmrc" ||
			(strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"))
		if !manifest && !helmCandidate {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(f.Directory, file)
		if err != nil {
			rel = file
		}
		rel = filepath.ToSlash(rel)
		if manifest {
			out = append(out, findDependencySources(rel, body, allowed)...)
		}
		if helmCandidate && IsHelmFile(file, body) {
			helmAllowed := allowed
			if len(f.AllowedRegistries) == 0 {
				helmAllowed = nil // no allowlist configured: skip the proxy-host reminder
			}
			out = append(out, findHelmSources(rel, body, helmAllowed)...)
			if !lockLoaded {
				lockLoaded = true
				var lerr error
				if lock, lerr = LoadHelmLock(f.Directory); lerr != nil {
					lockBad = true
					out = append(out, sourceFinding{File: HelmLockFile, Msg: "helm lock file is unreadable or invalid, so recorded chart digests cannot be checked", Risk: true})
				}
			}
			if !lockBad {
				out = append(out, findHelmLockGaps(rel, body, lock)...)
			}
			if base == "Chart.yaml" {
				lockBody, rerr := os.ReadFile(filepath.Join(filepath.Dir(file), "Chart.lock"))
				out = append(out, findChartLockSources(rel, body, lockBody, rerr == nil)...)
			}
		}
	}
	return out
}
