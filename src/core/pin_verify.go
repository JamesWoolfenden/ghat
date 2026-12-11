package core

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	// shortSHARe matches an abbreviated commit SHA (7-39 hex chars). Short
	// prefixes are cheap to collide, so they are not an immutable pin.
	shortSHARe = regexp.MustCompile(`^[0-9a-f]{7,39}$`)
	// pinCommentRe pulls the "# vX.Y.Z" tag out of a `uses: owner/repo@sha # vX.Y.Z` line.
	pinCommentRe = regexp.MustCompile(`\s#\s*(\S+)`)
)

// isShortSHA reports whether ref is an abbreviated commit SHA.
func isShortSHA(ref string) bool {
	return shortSHARe.MatchString(ref)
}

// pinTagFromLine returns the tag named in a trailing "# tag" comment, or "".
func pinTagFromLine(line string) string {
	_, after, ok := strings.Cut(line, "uses:")
	if !ok {
		return ""
	}
	if m := pinCommentRe.FindStringSubmatch(after); m != nil {
		return m[1]
	}
	return ""
}

func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "status 404") || strings.Contains(s, "status 422")
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// checkPinComment verifies that the "# tag" comment beside a SHA pin really
// resolves to that SHA. Reviewers trust the comment, so a wrong label (or a
// moved tag) hides what is actually being run.
func checkPinComment(d dep, token string) checkResult {
	if d.pinnedSHA == "" || d.pinnedTag == "" {
		return checkResult{"pin-comment", checkSkip, "no tag comment"}
	}
	got, ok, err := tagMatchesPin(d.owner+"/"+d.repo, d.pinnedTag, d.pinnedSHA, token)
	if err != nil {
		if isNotFound(err) {
			return checkResult{"pin-comment", checkFail, fmt.Sprintf("tag %s not found upstream", d.pinnedTag)}
		}
		return checkResult{"pin-comment", checkSkip, "lookup failed"}
	}
	if !ok {
		return checkResult{"pin-comment", checkFail,
			fmt.Sprintf("tag %s → %s, pinned %s", d.pinnedTag, shortSHA(got), shortSHA(d.pinnedSHA))}
	}
	return checkResult{"pin-comment", checkPass, ""}
}

// checkUpstreamPin verifies that the pinned SHA belongs to the upstream repo
// rather than only to a fork. GitHub keeps a repo and its forks in one object
// store, so owner/repo@sha resolves even for a commit that exists only in a
// fork ("imposter commit").
//
// A SHA is accepted when the tag in its comment resolves to it (tags in the
// upstream repo's own ref namespace), or when it is reachable from the default
// branch. Anything else fails.
func checkUpstreamPin(d dep, repo map[string]interface{}, token string) checkResult {
	if d.pinnedSHA == "" {
		return checkResult{"upstream-pin", checkSkip, "no SHA pin"}
	}

	if d.pinnedTag != "" {
		if _, ok, err := tagMatchesPin(d.owner+"/"+d.repo, d.pinnedTag, d.pinnedSHA, token); err == nil && ok {
			return checkResult{"upstream-pin", checkPass, ""}
		}
	}

	branch, _ := repo["default_branch"].(string)
	if branch == "" {
		return checkResult{"upstream-pin", checkSkip, "no default branch"}
	}

	u := fmt.Sprintf("https://api.github.com/repos/%s/%s/compare/%s...%s",
		d.owner, d.repo, url.PathEscape(branch), d.pinnedSHA)
	body, err := GetGithubBody(token, u)
	if err != nil {
		if isNotFound(err) {
			return checkResult{"upstream-pin", checkFail, "SHA not in upstream history (fork-only or missing)"}
		}
		return checkResult{"upstream-pin", checkSkip, "lookup failed"}
	}
	m, _ := body.(map[string]interface{})
	switch status, _ := m["status"].(string); status {
	case "identical", "behind":
		return checkResult{"upstream-pin", checkPass, ""}
	case "":
		return checkResult{"upstream-pin", checkSkip, "lookup failed"}
	default:
		return checkResult{"upstream-pin", checkFail,
			fmt.Sprintf("SHA not reachable from %s (%s) and no matching tag", branch, status)}
	}
}

// preCommitRevRe matches `rev: <sha> # tag` (optionally `# frozen: tag`, the
// format pre-commit's own autoupdate --freeze writes).
var preCommitRevRe = regexp.MustCompile(`rev:\s*([0-9a-f]{40})\s+#\s*(?:frozen:\s*)?(\S+)`)

// preCommitPinTags maps each pinned SHA in a .pre-commit-config.yaml to the
// tag named in its trailing comment. The YAML parser drops comments, so this
// reads the raw text.
func preCommitPinTags(data []byte) map[string]string {
	tags := map[string]string{}
	for _, m := range preCommitRevRe.FindAllSubmatch(data, -1) {
		tags[string(m[1])] = string(m[2])
	}
	return tags
}

// ownerRepoParts splits "owner/repo[/path]" into [owner, repo]. Missing parts
// come back empty so callers can index it safely.
func ownerRepoParts(action string) [2]string {
	parts := strings.SplitN(action, "/", 3)
	var out [2]string
	for i := 0; i < 2 && i < len(parts); i++ {
		out[i] = parts[i]
	}
	return out
}

// existingPinSHA returns the commit SHA an action ref is already pinned to,
// whether in "sha # tag" form (currentSHA) or as a bare 40-char SHA. action is
// the "name@ref" split; it returns "" when the ref is not a SHA pin.
func existingPinSHA(action []string, currentSHA string) string {
	if currentSHA != "" {
		return currentSHA
	}
	if len(action) > 1 {
		if first := strings.Fields(action[1]); len(first) > 0 && shaRe.MatchString(first[0]) {
			return first[0]
		}
	}
	return ""
}

// verifyPin runs the upstream-pin check for a single dep, fetching the repo's
// default branch only when the tag comment alone doesn't settle it. A lookup
// failure is a skip, never a fail, so offline runs behave as before.
func verifyPin(d dep, token string) checkResult {
	if d.owner == "" || d.repo == "" {
		return checkResult{"upstream-pin", checkSkip, "not an owner/repo action"}
	}
	res := checkUpstreamPin(d, nil, token)
	if res.outcome != checkSkip || res.detail != "no default branch" {
		return res
	}
	body, err := GetGithubBody(token, "https://api.github.com/repos/"+d.owner+"/"+d.repo)
	if err != nil {
		return checkResult{"upstream-pin", checkSkip, "lookup failed"}
	}
	repo, _ := body.(map[string]interface{})
	return checkUpstreamPin(d, repo, token)
}
