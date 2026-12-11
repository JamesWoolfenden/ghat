package core

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestParseImageTag(t *testing.T) {
	good := map[string]string{"3.11-slim": "-slim", "v1.2.3": "", "20240101": "", "1.22.3-bookworm-slim": "-bookworm-slim"}
	for tag, suffix := range good {
		got, ok := parseImageTag(tag)
		if !ok || got.suffix != suffix {
			t.Errorf("%q: got %+v ok=%v", tag, got, ok)
		}
	}
	for _, tag := range []string{"latest", "bookworm", "3.13.0b1", "", "v", "stable-slim"} {
		if _, ok := parseImageTag(tag); ok {
			t.Errorf("%q is not a version stream and must not parse", tag)
		}
	}
}

func TestNewestImageTagKeepsTheStream(t *testing.T) {
	tags := []string{
		"3.10-slim", "3.11-slim", "3.12-slim", "3.13-slim", // the stream
		"3.13", "3.13-alpine", "3.13.1-slim", "3.13.1", // other streams
		"4.0-rc1-slim", "latest", "bookworm", // not versions, or other suffix
	}
	if got := newestImageTag("3.11-slim", tags, 0, nil); got != "3.13-slim" {
		t.Errorf("got %q, want 3.13-slim: same suffix and precision, newest wins", got)
	}
	if got := newestImageTag("3.11", tags, 0, nil); got != "3.13" {
		t.Errorf("got %q, want 3.13: no suffix stays no suffix", got)
	}
	if got := newestImageTag("3.11.2", []string{"3.11.9", "3.12.1", "3.12"}, 0, nil); got != "3.12.1" {
		t.Errorf("got %q, want 3.12.1: three components stay three, majors included", got)
	}
	if got := newestImageTag("v1.2.3", []string{"1.9.0", "v1.4.0", "v1.10.0"}, 0, nil); got != "v1.10.0" {
		t.Errorf("got %q, want v1.10.0: the v prefix is part of the stream, and 10 > 9", got)
	}
	if got := newestImageTag("3.13-slim", tags, 0, nil); got != "3.13-slim" {
		t.Errorf("got %q: nothing newer, so no change and never a downgrade", got)
	}
	for _, cur := range []string{"latest", "bookworm"} {
		if got := newestImageTag(cur, tags, 0, nil); got != cur {
			t.Errorf("%q is not a version and must stay as written, got %q", cur, got)
		}
	}
}

func TestNewestImageTagHonoursTheCooldown(t *testing.T) {
	age := map[string]int{"1.1": 60, "1.2": 10, "1.3": 1}
	created := func(tag string) (time.Time, error) {
		d, ok := age[tag]
		if !ok {
			return time.Time{}, fmt.Errorf("no such tag")
		}
		return time.Now().Add(-time.Duration(d) * 24 * time.Hour), nil
	}
	tags := []string{"1.0", "1.1", "1.2", "1.3"}

	if got := newestImageTag("1.0", tags, 7, created); got != "1.2" {
		t.Errorf("7 days: got %q, want 1.2 (1.3 is 1 day old)", got)
	}
	if got := newestImageTag("1.0", tags, 30, created); got != "1.1" {
		t.Errorf("30 days: got %q, want 1.1", got)
	}
	if got := newestImageTag("1.0", tags, 365, created); got != "1.0" {
		t.Errorf("365 days: got %q, want to stay on 1.0 when nothing newer is old enough", got)
	}
	// 1.3 cannot be dated: do not fall back to an older tag or to the newest.
	delete(age, "1.3")
	if got := newestImageTag("1.0", tags, 7, created); got != "1.0" {
		t.Errorf("undatable candidate: got %q, want to stay on 1.0 rather than fail open", got)
	}
}

func TestUpgradeImageTagGuards(t *testing.T) {
	old := listImageTagsFunc
	t.Cleanup(func() { listImageTagsFunc = old })
	listImageTagsFunc = func(ImageReference) ([]string, error) { return []string{"1.0", "1.1", "2.0"}, nil }

	ref := ImageReference{Registry: "docker.io", Repository: "library/app", Tag: "1.0"}
	if got := (&Flags{}).upgradeImageTag(ref); got != "2.0" {
		t.Fatalf("default: got %q, want the newest (2.0), majors included", got)
	}
	if got := (&Flags{PinOnly: true}).upgradeImageTag(ref); got != "1.0" {
		t.Errorf("--pin-only: got %q, want the tag as written", got)
	}
	fixed := ref
	fixed.Fixed = true
	if got := (&Flags{}).upgradeImageTag(fixed); got != "1.0" {
		t.Errorf("a tag from a variable: got %q, want it untouched", got)
	}
	implicit := ref
	implicit.TagImplicit = true
	if got := (&Flags{}).upgradeImageTag(implicit); got != "1.0" {
		t.Errorf("an implicit tag is resolved elsewhere: got %q", got)
	}
	listImageTagsFunc = func(ImageReference) ([]string, error) { return nil, fmt.Errorf("registry down") }
	if got := (&Flags{}).upgradeImageTag(ref); got != "1.0" {
		t.Errorf("a registry failure must keep the tag, got %q", got)
	}
}

func TestRetagPrefix(t *testing.T) {
	up := ImageReference{Tag: "3.13-slim", UpgradedFrom: "3.11-slim"}
	if got := retagPrefix("registry.example.com/team/python:3.11-slim", up); got != "registry.example.com/team/python:3.13-slim" {
		t.Errorf("got %q", got)
	}
	if got := retagPrefix("python:3.11-slim", ImageReference{Tag: "3.11-slim"}); got != "python:3.11-slim" {
		t.Errorf("no upgrade, no change: got %q", got)
	}
	if got := retagPrefix("python", up); got != "python" {
		t.Errorf("a prefix that does not end in the old tag is left alone, got %q", got)
	}
}

// TestGetImageDigestUpgradesAgainstARegistry runs the real getImageDigest against
// an in-memory registry: real tag listing, real creation dates, real digests.
func TestGetImageDigestUpgradesAgainstARegistry(t *testing.T) {
	srv := httptest.NewServer(registry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	digests := map[string]string{}
	for tag, daysAgo := range map[string]int{"1.0": 60, "1.1": 10, "1.2": 1} {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		img, err = mutate.Time(img, time.Now().Add(-time.Duration(daysAgo)*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		ref, err := name.ParseReference(host + "/team/app:" + tag)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		digests[tag] = d.String()
	}

	resolve := func(flags *Flags, image string) (string, ImageReference) {
		ref := parseImageReference(image)
		digest, err := flags.getImageDigest(&ref)
		if err != nil {
			t.Fatal(err)
		}
		return digest, ref
	}
	week := uint(7)

	d, ref := resolve(&Flags{}, host+"/team/app:1.0")
	if ref.Tag != "1.2" || d != digests["1.2"] {
		t.Errorf("no cooldown: tag %q digest ok=%v, want 1.2 and its digest", ref.Tag, d == digests["1.2"])
	}
	d, ref = resolve(&Flags{Days: &week}, host+"/team/app:1.0")
	if ref.Tag != "1.1" || d != digests["1.1"] {
		t.Errorf("--stable 7: tag %q digest ok=%v, want 1.1 (1.2 is a day old)", ref.Tag, d == digests["1.1"])
	}
	if ref.UpgradedFrom != "1.0" {
		t.Errorf("UpgradedFrom = %q, want 1.0", ref.UpgradedFrom)
	}
	d, ref = resolve(&Flags{PinOnly: true}, host+"/team/app:1.0")
	if ref.Tag != "1.0" || d != digests["1.0"] || ref.UpgradedFrom != "" {
		t.Errorf("--pin-only: tag %q, want 1.0 pinned without moving", ref.Tag)
	}
	// Already pinned with its tag inline: the upgrade must carry through to the text.
	d, ref = resolve(&Flags{}, host+"/team/app:1.0@"+digests["1.0"])
	if got := retagPrefix(host+"/team/app:1.0", ref) + "@" + d; got != host+"/team/app:1.2@"+digests["1.2"] {
		t.Errorf("a pinned image must move tag and digest together, got %q", got)
	}
}
