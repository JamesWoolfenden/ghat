package core

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	oldSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	newSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func sampleDiff() string {
	return "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n" +
		"--- a/.github/workflows/ci.yml\n+++ b/.github/workflows/ci.yml\n@@ -5 +5 @@\n" +
		"-      - uses: actions/checkout@" + oldSHA + " # v4.1.0\n" +
		"+      - uses: actions/checkout@" + newSHA + " # v4.2.2\n" +
		"@@ -9 +9 @@\n" +
		"-      - uses: actions/setup-go@v5\n" +
		"+      - uses: actions/setup-go@" + newSHA + " # v5.1.0\n" +
		"@@ -12 +12 @@\n" +
		"-      - uses: some/action@" + oldSHA + " # v1.0.0\n" +
		"+      - uses: some/action@" + newSHA + " # v1.0.0\n" +
		"@@ -20 +20 @@\n" +
		"-      - uses: unrelated/thing@v1\n+      - uses: unrelated/thing@v2\n"
}

func TestParseBumps(t *testing.T) {
	bumps := parseBumps(sampleDiff())
	if len(bumps) != 3 {
		t.Fatalf("got %d bumps, want 3 (SHA pins only): %+v", len(bumps), bumps)
	}
	byAction := map[string]bump{}
	for _, b := range bumps {
		byAction[b.action] = b
	}

	co := byAction["actions/checkout"]
	if co.oldSHA != oldSHA || co.newSHA != newSHA || co.oldTag != "v4.1.0" || co.newTag != "v4.2.2" || co.movedTag {
		t.Errorf("checkout bump wrong: %+v", co)
	}
	// First-time pin: the old ref was a floating tag, not a SHA.
	sg := byAction["actions/setup-go"]
	if sg.oldSHA != "" || sg.oldTag != "v5" || sg.newTag != "v5.1.0" {
		t.Errorf("setup-go bump wrong: %+v", sg)
	}
	// Same tag, different commit: flagged as moved.
	if !byAction["some/action"].movedTag {
		t.Errorf("same tag with a new SHA must be flagged as moved: %+v", byAction["some/action"])
	}
}

func TestPRBodyFromDiff(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/actions/checkout/releases/tags/v4.2.2":
			_, _ = w.Write([]byte(`{"published_at":"2026-12-04T12:00:00Z"}`))
		case "/repos/actions/setup-go/releases/tags/v5.1.0":
			_, _ = w.Write([]byte(`{"published_at":"2026-12-08T12:00:00Z"}`))
		case "/repos/some/action/releases/tags/v1.0.0":
			http.NotFound(w, r)
		case "/repos/some/action/commits/" + newSHA:
			_, _ = w.Write([]byte(`{"commit":{"committer":{"date":"2026-11-29T12:00:00Z"}}}`))
		default:
			http.NotFound(w, r)
		}
	})

	body := prBodyFromDiff(sampleDiff(), "", now)

	for _, want := range []string{
		prBody,
		"### ⚠ Moved tags",
		"`some/action` **v1.0.0**",
		"| `actions/checkout` | v4.1.0 (`aaaaaaa`) | v4.2.2 (`bbbbbbb`) | 5 days |",
		"| `actions/setup-go` | v5 | v5.1.0 (`bbbbbbb`) | 1 day |",
		"https://github.com/actions/checkout/compare/" + oldSHA + "..." + newSHA,
		"https://github.com/actions/setup-go/compare/v5..." + newSHA,
		"| `some/action` | v1.0.0 (`aaaaaaa`) | v1.0.0 (`bbbbbbb`) | 10 days |", // falls back to commit date
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q\n---\n%s", want, body)
		}
	}
	if strings.Contains(body, "unrelated/thing") {
		t.Error("a non-SHA change must not appear in the table")
	}
}

func TestPRBodyFromDiff_NoBumpsAndUnknownAge(t *testing.T) {
	fakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })

	if got := prBodyFromDiff("", "", time.Now()); got != prBody {
		t.Errorf("empty diff must give the plain body, got %q", got)
	}
	body := prBodyFromDiff(sampleDiff(), "", time.Now())
	if !strings.Contains(body, "| unknown |") {
		t.Errorf("age lookup failure must say unknown:\n%s", body)
	}
}
