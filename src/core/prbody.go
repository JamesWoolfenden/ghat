package core

import (
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

// maxBodyBumps caps how many dependencies get a release-age lookup, so a huge
// org sweep doesn't spend its API budget on the PR description.
const maxBodyBumps = 40

// usesDiffRe matches a `uses: owner/repo[/path]@ref [# tag]` line in a diff.
var usesDiffRe = regexp.MustCompile(`uses:\s*["']?([A-Za-z0-9_.\-]+/[A-Za-z0-9_.\-/]+)@([^\s"'#]+)(?:\s+#\s*(\S+))?`)

// bump is one action whose reference changed in a diff.
type bump struct {
	action         string
	oldRef, oldSHA string // oldSHA is "" when the old ref was not a full SHA
	oldTag         string
	newSHA, newTag string
	age            int // days since the new release/commit, -1 when unknown
	ageKnown       bool
	movedTag       bool
	repoSlug       string // owner/repo, for links
}

type diffRef struct{ ref, tag string }

// parseBumps pairs the removed and added `uses:` lines in a unified diff.
func parseBumps(diff string) []bump {
	removed := map[string][]diffRef{}
	var out []bump
	for _, line := range strings.Split(diff, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "+++ "):
			removed = map[string][]diffRef{} // new file: don't pair across files
			continue
		case strings.HasPrefix(line, "---"), strings.HasPrefix(line, "@@"):
			continue
		}
		if len(line) == 0 || (line[0] != '-' && line[0] != '+') {
			continue
		}
		m := usesDiffRe.FindStringSubmatch(line[1:])
		if m == nil {
			continue
		}
		action, ref, tag := m[1], m[2], m[3]
		if line[0] == '-' {
			removed[action] = append(removed[action], diffRef{ref, tag})
			continue
		}
		q := removed[action]
		if len(q) == 0 {
			continue
		}
		old := q[0]
		removed[action] = q[1:]

		b := bump{action: action, oldRef: old.ref, oldTag: old.tag, newTag: tag, age: -1}
		if shaRe.MatchString(ref) {
			b.newSHA = ref
		}
		if shaRe.MatchString(old.ref) {
			b.oldSHA = old.ref
		} else if b.oldTag == "" {
			b.oldTag = old.ref // a floating tag such as "v4"
		}
		if b.newSHA == "" || b.oldRef == ref {
			continue // not a pin we can describe, or nothing changed
		}
		o := ownerRepoParts(action)
		b.repoSlug = o[0] + "/" + o[1]
		b.movedTag = b.oldSHA != "" && b.oldTag != "" && b.oldTag == b.newTag
		out = append(out, b)
	}
	return out
}

// releaseAgeDays returns how many days ago tag (or, failing that, sha) was
// published in slug. ok is false when neither can be found.
func releaseAgeDays(slug, tag, sha, token string, now time.Time) (int, bool) {
	try := func(url string, pick func(map[string]interface{}) string) (int, bool) {
		body, err := GetGithubBody(token, url)
		if err != nil {
			return 0, false
		}
		m, _ := body.(map[string]interface{})
		t, err := time.Parse(time.RFC3339, pick(m))
		if err != nil {
			return 0, false
		}
		d := int(now.Sub(t).Hours() / 24)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	if tag != "" {
		if d, ok := try("https://api.github.com/repos/"+slug+"/releases/tags/"+tag, func(m map[string]interface{}) string {
			s, _ := m["published_at"].(string)
			return s
		}); ok {
			return d, true
		}
	}
	return try("https://api.github.com/repos/"+slug+"/commits/"+sha, func(m map[string]interface{}) string {
		c, _ := m["commit"].(map[string]interface{})
		cm, _ := c["committer"].(map[string]interface{})
		s, _ := cm["date"].(string)
		return s
	})
}

// renderBumps appends the review table to the standard PR body.
func renderBumps(base string, bumps []bump) string {
	if len(bumps) == 0 {
		return base
	}
	sort.SliceStable(bumps, func(i, j int) bool { return bumps[i].action < bumps[j].action })

	var sb strings.Builder
	sb.WriteString(base)

	var moved []bump
	for _, b := range bumps {
		if b.movedTag {
			moved = append(moved, b)
		}
	}
	if len(moved) > 0 {
		sb.WriteString("\n\n### ⚠ Moved tags — review before merging\n\n")
		sb.WriteString("The same tag now points at a different commit. This can be a legitimate re-release, or a rewritten tag.\n\n")
		for _, b := range moved {
			fmt.Fprintf(&sb, "- `%s` **%s**: `%s` → `%s` ([compare](https://github.com/%s/compare/%s...%s))\n",
				b.action, b.newTag, shortSHA(b.oldSHA), shortSHA(b.newSHA), b.repoSlug, b.oldSHA, b.newSHA)
		}
	}

	sb.WriteString("\n\n### Changes\n\n| Dependency | From | To | Release age | Diff |\n|---|---|---|---|---|\n")
	for _, b := range bumps {
		from := b.oldTag
		if b.oldSHA != "" {
			from = fmt.Sprintf("%s (`%s`)", orDash(b.oldTag), shortSHA(b.oldSHA))
		}
		to := fmt.Sprintf("%s (`%s`)", orDash(b.newTag), shortSHA(b.newSHA))
		age := "unknown"
		if b.ageKnown {
			age = fmt.Sprintf("%d day%s", b.age, map[bool]string{true: "", false: "s"}[b.age == 1])
		}
		base := b.oldSHA
		if base == "" {
			base = b.oldRef
		}
		fmt.Fprintf(&sb, "| `%s` | %s | %s | %s | [compare](https://github.com/%s/compare/%s...%s) |\n",
			b.action, orDash(from), to, age, b.repoSlug, base, b.newSHA)
	}
	return sb.String()
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// buildPRBody describes the uncommitted changes in dir: old → new, release age,
// compare links and moved-tag warnings, so reviewers can judge whether the new
// version is safe to take. It never fails; on any problem it returns the plain
// body.
func buildPRBody(dir, token string) string {
	out, err := exec.Command("git", "-C", dir, "diff", "--no-color", "-U0").Output()
	if err != nil {
		return prBody
	}
	return prBodyFromDiff(string(out), token, time.Now())
}

func prBodyFromDiff(diff, token string, now time.Time) string {
	bumps := parseBumps(diff)
	if len(bumps) > maxBodyBumps {
		bumps = bumps[:maxBodyBumps]
	}
	for i := range bumps {
		b := &bumps[i]
		b.age, b.ageKnown = releaseAgeDays(b.repoSlug, b.newTag, b.newSHA, token, now)
	}
	return renderBumps(prBody, bumps)
}
