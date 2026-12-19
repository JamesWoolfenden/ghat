package core

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/rs/zerolog/log"
)

// helmIndexResult memoises one repository's index fetch, failures included.
type helmIndexResult struct {
	index *helmIndex
	err   error
}

// helmLockRoot is the directory holding .ghat/: the scan directory, or the
// current directory for a single file.
func (f *Flags) helmLockRoot() string {
	if f.File != "" || f.Directory == "" {
		return "."
	}
	return f.Directory
}

func (f *Flags) helmLockPath() string {
	return filepath.Join(f.helmLockRoot(), filepath.FromSlash(HelmLockFile))
}

// loadHelmLockOnce loads the lock the first time it is needed.
func (f *Flags) loadHelmLockOnce() *HelmLock {
	if f.helmLock != nil || f.helmLockErr != nil {
		return f.helmLock
	}
	lock, err := LoadHelmLock(f.helmLockRoot())
	if err != nil {
		f.helmLockErr = err
		log.Warn().Err(err).Msg("cannot read helm lock, not recording digests")
		return nil
	}
	f.helmLock = lock
	f.helmLockBefore, _ = lock.Render()
	return lock
}

// helmIndexFor fetches a repository's index once per run.
func (f *Flags) helmIndexFor(repository string) (*helmIndex, error) {
	key := normalizeHelmRepo(repository)
	if r, ok := f.helmIndexes[key]; ok {
		return r.index, r.err
	}
	idx, err := helmIndexFetch(repository)
	if f.helmIndexes == nil {
		f.helmIndexes = map[string]helmIndexResult{}
	}
	f.helmIndexes[key] = helmIndexResult{idx, err}
	return idx, err
}

// recordHelmLocks records the digest of each classic-repository chart in the
// lock. Anything that cannot be resolved is skipped with a warning.
func (f *Flags) recordHelmLocks(refs []HelmChartRef) {
	for _, ref := range refs {
		if !helmLockEligible(ref) {
			continue
		}
		lock := f.loadHelmLockOnce()
		if lock == nil {
			return
		}
		id := ref.Chart + ":" + ref.Version
		old, have := lock.Lookup(ref.Repository, ref.Chart, ref.Version)

		idx, err := f.helmIndexFor(ref.Repository)
		if err != nil {
			log.Warn().Err(err).Str("chart", id).Msg("cannot fetch helm repository index, skipping")
			continue
		}
		digest, created, ok := idx.Find(ref.Chart, ref.Version)
		if !ok {
			log.Warn().Str("chart", id).Msg("helm repository index has no digest for this version, skipping")
			continue
		}

		if have {
			if old.Digest == digest {
				continue
			}
			if f.keepMovedTag(ref.Repository+"/"+id, old.Digest, digest, "") {
				continue
			}
		} else if f.Stable != nil && *f.Stable > 0 {
			switch {
			case created.IsZero():
				log.Warn().Str("chart", id).Msg("--stable could not be applied to this chart: no creation time found, recording it anyway")
			case time.Since(created) < time.Duration(*f.Stable)*24*time.Hour:
				log.Info().Str("chart", id).Msg("chart version is inside the --stable cooldown, skipping")
				continue
			}
		}
		lock.Set(HelmLockEntry{Repository: ref.Repository, Chart: ref.Chart, Version: ref.Version, Digest: digest})
	}
}

// flushHelmLock writes the lock when something was recorded.
func (f *Flags) flushHelmLock() error {
	if f.helmLockErr != nil {
		err := f.helmLockErr
		f.helmLockErr = nil
		return err
	}
	if f.helmLock == nil || !f.helmLock.dirty {
		return nil
	}
	after, err := f.helmLock.Render()
	if err != nil {
		return err
	}
	f.helmLock.dirty = false
	if string(after) == string(f.helmLockBefore) {
		return nil
	}
	path := f.helmLockPath()
	f.printDiff(path, string(f.helmLockBefore), string(after))
	f.helmLockBefore = after
	if f.DryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("failed to create %s: %w", filepath.Dir(path), err)
	}
	if err := safeWriteFile(path, after, 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}
