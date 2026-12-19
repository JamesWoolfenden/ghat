package core

import (
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
	"gopkg.in/yaml.v3"
)

// findHelmLockGaps flags eligible classic-repository chart references that have
// no entry in the helm lock. It is pure: no network, no file access.
func findHelmLockGaps(path string, body []byte, lock *HelmLock) []sourceFinding {
	if lock == nil {
		lock = &HelmLock{}
	}
	var out []sourceFinding
	for _, r := range AnalyzeHelm(path, body) {
		if !helmLockEligible(r) {
			continue
		}
		if _, ok := lock.Lookup(r.Repository, r.Chart, r.Version); ok {
			continue
		}
		msg := fmt.Sprintf("helm chart %q version %s has no digest recorded in %s; run ghat kube to record it", r.Chart, r.Version, HelmLockFile)
		if r.Line > 0 {
			msg = fmt.Sprintf("line %d: %s", r.Line, msg)
		}
		out = append(out, sourceFinding{File: path, Msg: msg, Risk: true})
	}
	return out
}

type chartDep struct {
	Name       string `yaml:"name"`
	Version    string `yaml:"version"`
	Repository string `yaml:"repository"`
}

func readChartDeps(body []byte) []chartDep {
	var doc struct {
		Dependencies []chartDep `yaml:"dependencies"`
	}
	if yaml.Unmarshal(body, &doc) != nil {
		return nil
	}
	return doc.Dependencies
}

// findChartLockSources checks a Chart.yaml with http(s) dependencies against its
// sibling Chart.lock: the lock must exist, list each dependency (by name and
// repository) and hold a version the Chart.yaml constraint allows.
func findChartLockSources(chartYamlPath string, chartYaml, chartLock []byte, lockExists bool) []sourceFinding {
	var deps []chartDep
	for _, d := range readChartDeps(chartYaml) {
		repo := strings.ToLower(strings.TrimSpace(d.Repository))
		if strings.HasPrefix(repo, "https://") || strings.HasPrefix(repo, "http://") {
			deps = append(deps, d)
		}
	}
	if len(deps) == 0 {
		return nil
	}
	if !lockExists {
		return []sourceFinding{{File: chartYamlPath, Msg: "Chart.yaml has repository dependencies but no Chart.lock; run helm dependency update to create one", Risk: true}}
	}
	locked := readChartDeps(chartLock)
	var out []sourceFinding
	for _, d := range deps {
		var found *chartDep
		for i := range locked {
			if locked[i].Name == d.Name && normalizeHelmRepo(locked[i].Repository) == normalizeHelmRepo(d.Repository) {
				found = &locked[i]
				break
			}
		}
		if found == nil {
			out = append(out, sourceFinding{File: chartYamlPath, Msg: fmt.Sprintf("dependency %q (%s) is not in Chart.lock", d.Name, d.Repository), Risk: true})
			continue
		}
		c, err := semver.NewConstraint(d.Version)
		if err != nil {
			continue
		}
		v, err := semver.NewVersion(found.Version)
		if err != nil {
			continue
		}
		if !c.Check(v) {
			out = append(out, sourceFinding{File: chartYamlPath, Msg: fmt.Sprintf("dependency %q is locked at %s in Chart.lock, which does not satisfy %q in Chart.yaml", d.Name, found.Version, d.Version), Risk: true})
		}
	}
	return out
}
