package core

import (
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"
)

// MovedTagsError reports pinned tags that now resolve to a different commit or
// digest. The existing pins were kept; the run fails so the move gets a human
// review instead of being written in.
type MovedTagsError struct {
	Refs []string
}

func (e *MovedTagsError) Error() string {
	return fmt.Sprintf("%d moved tag(s) kept at their existing pin (review, then rerun with --accept-moved-tags): %s",
		len(e.Refs), strings.Join(e.Refs, ", "))
}

// keepMovedTag is called when a pinned tag now resolves somewhere else. It logs
// the move and reports whether the existing pin must be kept: true unless the
// user passed --accept-moved-tags. A kept pin is recorded so the action fails.
func (f *Flags) keepMovedTag(ref, from, to, extra string) bool {
	log.Warn().Msgf("SUSPICIOUS: %s — pinned %s now resolves to %s with the same tag%s. "+
		"The tag may have been moved. Verify before accepting.", ref, from, to, extra)
	if f.AcceptMovedTags {
		log.Warn().Str("ref", ref).Msg("--accept-moved-tags: writing the new pin")
		return false
	}
	log.Warn().Str("ref", ref).Msg("kept existing pin")
	f.movedTags = append(f.movedTags, ref)
	return true
}

// movedTagsErr returns the kept moved tags as an error, or nil.
func (f *Flags) movedTagsErr() error {
	if len(f.movedTags) == 0 {
		return nil
	}
	return &MovedTagsError{Refs: append([]string(nil), f.movedTags...)}
}

// onlyMovedTags reports whether every leaf of err is a *MovedTagsError, i.e. the
// run otherwise succeeded.
func onlyMovedTags(err error) bool {
	if err == nil {
		return true
	}
	if _, ok := err.(*MovedTagsError); ok {
		return true
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			if !onlyMovedTags(inner) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		if inner := e.Unwrap(); inner != nil {
			return onlyMovedTags(inner)
		}
	}
	return false
}
