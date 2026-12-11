package core

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/rs/zerolog/log"
)

// imageTagRe splits a tag into an optional "v", a dotted numeric version and a
// variant suffix: "3.11-slim" is 3.11 with -slim, "v1.2.3" is 1.2.3 with none.
// A tag that does not fit (latest, bookworm, 3.13.0b1) is not a version stream
// ghat can move along.
var imageTagRe = regexp.MustCompile(`^(v?)(\d+(?:\.\d+)*)(-[A-Za-z0-9._-]+)?$`)

type imageTag struct {
	name   string
	prefix string
	nums   []int
	suffix string
}

func parseImageTag(tag string) (imageTag, bool) {
	m := imageTagRe.FindStringSubmatch(tag)
	if m == nil {
		return imageTag{}, false
	}
	var nums []int
	for _, p := range strings.Split(m[2], ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return imageTag{}, false
		}
		nums = append(nums, n)
	}
	return imageTag{name: tag, prefix: m[1], nums: nums, suffix: m[3]}, true
}

// newerThan reports whether t's version is higher than o's.
func (t imageTag) newerThan(o imageTag) bool {
	for i := 0; i < len(t.nums) && i < len(o.nums); i++ {
		if t.nums[i] != o.nums[i] {
			return t.nums[i] > o.nums[i]
		}
	}
	return false
}

// sameStream reports whether o is the same kind of tag as t: same "v", same
// variant suffix and same number of version components. That is what keeps
// python:3.11-slim moving to 3.13-slim and never to 3.13.1 or 3.13-alpine.
func (t imageTag) sameStream(o imageTag) bool {
	return t.prefix == o.prefix && t.suffix == o.suffix && len(t.nums) == len(o.nums)
}

// newestImageTag picks the tag current should move to: the highest tag in the
// same stream, at least days old when days > 0. It returns current when nothing
// newer qualifies, or when a date cannot be found, so a cooldown never fails
// open and an upgrade never turns into a downgrade.
func newestImageTag(current string, tags []string, days uint, created func(tag string) (time.Time, error)) string {
	cur, ok := parseImageTag(current)
	if !ok {
		return current
	}
	var candidates []imageTag
	for _, t := range tags {
		if c, ok := parseImageTag(t); ok && cur.sameStream(c) && c.newerThan(cur) {
			candidates = append(candidates, c)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].newerThan(candidates[j]) })

	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	for lookups, c := range candidates {
		if days == 0 {
			return c.name
		}
		if lookups >= maxCooldownLookups {
			break
		}
		when, err := created(c.name)
		if err != nil || when.IsZero() {
			log.Warn().Err(err).Str("tag", c.name).Msg("cannot date image, not upgrading past the --stable cooldown")
			return current
		}
		if !when.After(cutoff) {
			return c.name
		}
	}
	return current
}

// listImageTagsFunc lists a repository's tags. A variable so tests avoid a registry.
var listImageTagsFunc = func(ref ImageReference) ([]string, error) {
	repo, err := name.NewRepository(ref.Registry + "/" + ref.Repository)
	if err != nil {
		return nil, err
	}
	return remote.List(repo, remote.WithAuthFromKeychain(authn.DefaultKeychain))
}

// upgradeImageTag returns the tag an explicitly tagged image should move to:
// the newest in its stream that is old enough for --stable. It is the image
// counterpart of what swot does for an Action. --pin-only, a tag held fixed by a
// variable, a tag that is not a version (latest, bookworm) and any registry
// failure leave the tag as written.
func (f *Flags) upgradeImageTag(ref ImageReference) string {
	if f.PinOnly || ref.Fixed || ref.TagImplicit || ref.Tag == "" {
		return ref.Tag
	}
	if _, ok := parseImageTag(ref.Tag); !ok {
		return ref.Tag
	}
	tags, err := listImageTagsFunc(ref)
	if err != nil {
		log.Debug().Err(err).Str("image", ref.Repository).Msg("cannot list tags, keeping the tag as written")
		return ref.Tag
	}
	var days uint
	if f.Days != nil {
		days = *f.Days
	}
	return newestImageTag(ref.Tag, tags, days, func(tag string) (time.Time, error) {
		return imageCreatedFunc(ref, tag)
	})
}
