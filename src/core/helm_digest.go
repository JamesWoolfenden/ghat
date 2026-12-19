package core

import (
	"regexp"
	"strings"
)

// helmDigestWritableSources is the "Verified digest syntax" table of the helm
// chart pinning design (docs/superpowers/specs/2026-12-19-helm-chart-pinning-design.md).
// A format is listed only when its consuming tool is known to accept a digest;
// a broken pin is worse than none, so anything else is audit-only.
//
//   - helmfile: releases[].version "<version>@sha256:<digest>", helmfile >= v1.3.0
//     (helmfile/helmfile#2398) with Helm >= v3.17.0 (helm/helm#12690).
//
// Not writable: Chart.yaml dependencies (version is semver only, helm/helm#32133),
// Argo CD Helm-OCI sources (the digest is passed as --version, argo-cd#25078),
// Terraform helm_release (terraform-provider-helm#1596 open, fix #1848 unmerged).
var helmDigestWritableSources = map[HelmSource]bool{
	HelmSourceHelmfile: true,
}

var helmDigestFormRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// helmDigestWritable reports whether ghat may write a digest pin into a chart
// reference read from source s. Unknown sources are not writable.
func helmDigestWritable(s HelmSource) bool {
	return helmDigestWritableSources[s]
}

// helmDigestForm returns where and how to pin ref to digest in a file of
// source s.
//
// field is the key whose scalar value is replaced; value is the complete new
// text of that value, unquoted and with no comment. Both are "" when nothing
// should be written: the source is not writable, ref is not an OCI chart, or
// digest is not "sha256:" followed by 64 lowercase hex characters.
//
// helmfile: field "version", value "<version>@<digest>", where <version> is
// ref.Version with any existing "@..." digest removed (re-pinning replaces the
// old digest), or "@<digest>" when ref has no version. The caller should pass
// ref with Version set to the concrete version the digest was resolved from.
// The version stays inside the value, so the writer's trailing "# <version>"
// comment, as for images, is optional here; the writer quotes the value as the
// file needs.
func helmDigestForm(s HelmSource, ref HelmChartRef, digest string) (field, value string) {
	if !helmDigestWritable(s) || !ref.IsOCI || !helmDigestFormRe.MatchString(digest) {
		return "", ""
	}
	switch s {
	case HelmSourceHelmfile:
		version, _, _ := strings.Cut(strings.TrimSpace(ref.Version), "@")
		return "version", version + "@" + digest
	}
	return "", ""
}
