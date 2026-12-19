package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// label tags a sweep sub-action error with its verb so errors.Join output is attributable.
func label(verb string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", verb, err)
}

const (
	ActionSwipe  = "swipe"
	ActionSwot   = "swot"
	ActionSift   = "sift"
	ActionStun   = "stun"
	ActionShake  = "shake"
	ActionKube   = "kube"
	ActionDock   = "dock"
	ActionSweep  = "sweep"
	ActionSub    = "sub"
	ActionAudit  = "audit"
	ActionHarden = "harden"
)

func (f *Flags) Action(action string) error {
	var err error

	if action == "" {
		return &actionIsEmptyError{}
	}

	if err = f.collectEntries(); err != nil {
		return err
	}

	err = errors.Join(executeAction(action, f), f.movedTagsErr())
	if err != nil {
		return &executeActionError{action: action, err: err}
	}

	return nil
}

// filterExcluded drops entries whose forward-slashed path matches pattern.
// The pattern is tried against the path relative to root (so ^tests/fixtures/
// works however deep GetFiles went, since it returns nested files as absolute
// paths) and against the path as given.
func filterExcluded(entries []string, root, pattern string) ([]string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}

	filtered := make([]string, 0, len(entries))
	for _, entry := range entries {
		rel := entry
		if root != "" {
			rel = relTo(root, entry)
		}
		if !re.MatchString(filepath.ToSlash(rel)) && !re.MatchString(filepath.ToSlash(entry)) {
			filtered = append(filtered, entry)
		}
	}

	return filtered, nil
}

func executeAction(action string, f *Flags) error {
	if f == nil {
		return &actionIsEmptyError{}
	}

	if f.File == "" && f.Directory == "" {
		return &dirAndFileEmptyError{}
	}

	switch action {
	case ActionSwipe:
		if f.File != "" {
			return f.UpdateModule(f.File)
		}

		return f.UpdateModules()
	case ActionSwot:
		{
			if f.File != "" {
				return f.UpdateGHA(f.File)
			}

			return f.UpdateGHAS()
		}
	case ActionSift:
		{
			return f.UpdateHooks()
		}
	case ActionStun:
		{
			return f.UpdateGitlab()
		}
	case ActionShake:
		{
			return f.UpdateProviders()
		}
	case ActionKube:
		if f.File != "" {
			content, err := os.ReadFile(f.File)
			if err == nil && IsHelmFile(f.File, content) {
				if !HasKubeResource(content) { // Terraform, Chart.yaml, helmfile: not a workload manifest
					return errors.Join(f.UpdateHelm(f.File), f.flushHelmLock())
				}
				return errors.Join(f.UpdateKube(f.File), f.UpdateHelm(f.File), f.flushHelmLock())
			}
			return f.UpdateKube(f.File)
		}
		return f.UpdateKubes()
	case ActionDock:
		if f.File != "" {
			return f.UpdateDockerfile(f.File)
		}
		return f.UpdateDockerfiles()
	case ActionSub:
		return f.UpdateSubmodules()
	case ActionAudit:
		return f.Audit()
	case ActionHarden:
		return f.Harden()
	case ActionSweep:
		return errors.Join(
			label(ActionSwot, f.UpdateGHAS()),
			label(ActionStun, f.UpdateGitlab()),
			label(ActionSift, f.UpdateHooks()),
			label(ActionSwipe, f.UpdateModules()),
			label(ActionShake, f.UpdateProviders()),
			label(ActionKube, f.UpdateKubes()),
			label(ActionDock, f.UpdateDockerfiles()),
			label(ActionSub, f.UpdateSubmodules()),
			label("cpan", f.UpdateCpanfile()),
		)
	}

	return nil
}
