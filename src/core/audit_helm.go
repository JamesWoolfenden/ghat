package core

import (
	"fmt"
	"net/url"
)

// findHelmSources audits the Helm chart references in one file. It is pure and
// makes no network requests. allowed is nil when no registry allowlist is
// configured; the proxy-host reminder is then skipped. Refs carrying # ghat:suppress yield nothing.
func findHelmSources(path string, body []byte, allowed map[string]bool) []sourceFinding {
	var out []sourceFinding
	add := func(r HelmChartRef, risk bool, format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if r.Line > 0 {
			msg = fmt.Sprintf("line %d: %s", r.Line, msg)
		}
		out = append(out, sourceFinding{File: path, Msg: msg, Risk: risk})
	}
	for _, r := range AnalyzeHelm(path, body) {
		if r.Suppressed {
			continue
		}
		if r.Insecure {
			add(r, true, "helm chart %q is fetched from %s over plain http://", r.Chart, redactHelmRepo(r.Repository))
		}
		if r.IsDigestPinned {
			continue
		}
		switch {
		case r.Version == "":
			add(r, true, "helm chart %q has no version, so it floats to the latest release", r.Chart)
		case r.IsRange:
			add(r, true, "helm chart %q version %q is a range, so it floats", r.Chart, r.Version)
		case r.IsOCI && helmDigestWritable(r.Source):
			add(r, true, "helm chart %q is an OCI chart pinned by version only; a digest pin (version@sha256:...) is available", r.Chart)
		}
		if h := hostOf(r.Repository); allowed != nil && h != "" && !allowed[h] {
			add(r, false, "helm chart %q comes from %s, which is outside the configured registry allowlist; the pin there must be a digest, not just a version", r.Chart, h)
		}
	}
	return out
}

// redactHelmRepo strips userinfo, query and fragment from a repository URL so
// findings never echo credentials. An unparseable value is reduced to its host
// part, or to a placeholder when none can be found.
func redactHelmRepo(repository string) string {
	u, err := url.Parse(repository)
	if err != nil || u.Host == "" {
		return "<unparseable repository>"
	}
	return u.Scheme + "://" + u.Host + u.Path
}
