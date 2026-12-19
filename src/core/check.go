package core

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jameswoolfenden/ghat/src/version"
)

// collectEntries fills f.Entries from f.File or f.Directory, applying f.Exclude.
func (f *Flags) collectEntries() error {
	var err error
	if f.File != "" {
		if _, statErr := os.Stat(f.File); statErr != nil {
			pwd, err := os.Getwd()
			if err != nil {
				return &workingDirectoryError{pwd}
			}
			f.File = filepath.Join(pwd, f.File)
		}
		f.Entries = append(f.Entries, f.File)
	} else {
		f.Entries, err = GetFiles(f.Directory)
		if err != nil {
			return &directoryReadError{f.Directory}
		}
	}

	if f.Exclude != "" {
		root := f.Directory
		if f.File != "" {
			root = "."
		}
		f.Entries, err = filterExcluded(f.Entries, root, f.Exclude)
		if err != nil {
			return &invalidExcludePatternError{pattern: f.Exclude, err: err}
		}
	}
	return nil
}

// CheckPins runs VerifyPins over every scanned file and returns the findings
// with paths relative to the working directory. It never writes.
func (f *Flags) CheckPins(opts VerifyOptions) ([]PinFinding, error) {
	if f.File == "" && f.Directory == "" {
		return nil, &dirAndFileEmptyError{}
	}
	if err := f.collectEntries(); err != nil {
		return nil, err
	}
	if opts.GitHubToken == "" {
		opts.GitHubToken = f.GitHubToken
	}
	if opts.HelmLockRoot == "" {
		opts.HelmLockRoot = f.Directory
		if f.File != "" {
			opts.HelmLockRoot = "."
		}
	}
	return f.checkPinsWith(NewVerifier(opts))
}

// checkPinsWith is CheckPins using an existing Verifier, so lookups are shared
// across calls (org --check runs it once per repository).
func (f *Flags) checkPinsWith(v *Verifier) ([]PinFinding, error) {
	if len(f.Entries) == 0 {
		if err := f.collectEntries(); err != nil {
			return nil, err
		}
	}
	v = v.withTrusted(f.TrustedRegistries)
	var out []PinFinding
	for _, entry := range f.Entries {
		if f.File == "" && isVendored(relTo(f.Directory, entry)) {
			continue
		}
		content, err := os.ReadFile(entry)
		if err != nil {
			continue
		}
		for _, finding := range v.Verify(entry, content) {
			finding.File = displayPath(finding.File)
			out = append(out, finding)
		}
	}
	SortFindings(out)
	return out, nil
}

// vendoredDirs hold third-party copies that never run as this repository's
// pipeline, so their pins are not this repository's to check.
var vendoredDirs = []string{"node_modules", "bower_components", "jspm_packages", "vendor", ".venv", "venv", "site-packages", ".terraform"}

// isVendoredDir reports whether a single directory name is a dependency directory.
func isVendoredDir(name string) bool {
	for _, d := range vendoredDirs {
		if name == d {
			return true
		}
	}
	return false
}

// relTo returns p relative to root when it is inside it, else p.
func relTo(root, p string) string {
	ar, err1 := filepath.Abs(root)
	ap, err2 := filepath.Abs(p)
	if err1 != nil || err2 != nil {
		return p
	}
	if rel, err := filepath.Rel(ar, ap); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return p
}

// IsVendoredPath reports whether p sits in a dependency directory below root
// (node_modules, vendor, virtualenvs, .terraform). Only the part of p under
// root counts, so a repository that is itself checked out inside a directory
// named vendor is not treated as vendored. With root "" the whole path counts.
func IsVendoredPath(root, p string) bool {
	if root != "" {
		p = relTo(root, p)
	}
	return isVendored(strings.ReplaceAll(p, `\`, "/"))
}

func isVendored(p string) bool {
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if isVendoredDir(part) {
			return true
		}
	}
	return false
}

// displayPath makes p relative to the working directory when it is inside it,
// with forward slashes, so reports and SARIF locations are repository-relative.
func displayPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		if wd, err := os.Getwd(); err == nil {
			if rel, err := filepath.Rel(wd, abs); err == nil && !strings.HasPrefix(rel, "..") {
				p = rel
			}
		}
	}
	return filepath.ToSlash(p)
}

// FailsAt reports whether any finding is at or above the severity threshold.
func FailsAt(findings []PinFinding, threshold string) bool {
	min := SeverityRank(threshold)
	if min == 0 {
		min = SeverityRank(SeverityError)
	}
	for _, f := range findings {
		if SeverityRank(f.Severity) >= min {
			return true
		}
	}
	return false
}

// WriteFindingsTable writes findings as aligned text with a summary line.
func WriteFindingsTable(w io.Writer, findings []PinFinding) error {
	counts := map[string]int{}
	for _, f := range findings {
		counts[f.Severity]++
		loc := f.File
		if f.Line > 0 {
			loc = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		ref := f.Ref
		if f.Tag != "" && !strings.Contains(ref, f.Tag) {
			ref += " (" + f.Tag + ")"
		}
		if _, err := fmt.Fprintf(w, "%-7s %-14s %-40s %s\n        %s\n", f.Severity, f.Check, loc, ref, f.Detail); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "\n%d error(s), %d warning(s), %d note(s)\n",
		counts[SeverityError], counts[SeverityWarning], counts[SeverityNote])
	return err
}

// WriteSARIF writes findings as a SARIF 2.1.0 log, one rule per check id, for
// upload to GitHub code scanning.
func WriteSARIF(w io.Writer, findings []PinFinding) error {
	type text struct {
		Text string `json:"text"`
	}
	type rule struct {
		ID                   string            `json:"id"`
		Name                 string            `json:"name"`
		ShortDescription     text              `json:"shortDescription"`
		DefaultConfiguration map[string]string `json:"defaultConfiguration"`
		HelpURI              string            `json:"helpUri"`
	}
	type region struct {
		StartLine int `json:"startLine"`
	}
	type physical struct {
		ArtifactLocation map[string]string `json:"artifactLocation"`
		Region           *region           `json:"region,omitempty"`
	}
	type location struct {
		PhysicalLocation physical `json:"physicalLocation"`
	}
	type result struct {
		RuleID    string     `json:"ruleId"`
		Level     string     `json:"level"`
		Message   text       `json:"message"`
		Locations []location `json:"locations"`
	}

	used := map[string]string{} // check -> most severe level seen
	results := make([]result, 0, len(findings))
	for _, f := range findings {
		if SeverityRank(f.Severity) > SeverityRank(used[f.Check]) {
			used[f.Check] = f.Severity
		}
		var reg *region
		if f.Line > 0 {
			reg = &region{StartLine: f.Line}
		}
		msg := f.Ref
		if f.Detail != "" {
			msg += ": " + f.Detail
		}
		results = append(results, result{
			RuleID:  "ghat/" + f.Check,
			Level:   f.Severity,
			Message: text{msg},
			Locations: []location{{PhysicalLocation: physical{
				ArtifactLocation: map[string]string{"uri": f.File},
				Region:           reg,
			}}},
		})
	}

	ids := make([]string, 0, len(used))
	for id := range used {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	rules := make([]rule, 0, len(ids))
	for _, id := range ids {
		rules = append(rules, rule{
			ID:                   "ghat/" + id,
			Name:                 id,
			ShortDescription:     text{PinChecks[id]},
			DefaultConfiguration: map[string]string{"level": used[id]},
			HelpURI:              "https://github.com/JamesWoolfenden/ghat#check",
		})
	}

	log := map[string]interface{}{
		"$schema": "https://json.schemastore.org/sarif-2.1.0.json",
		"version": "2.1.0",
		"runs": []interface{}{map[string]interface{}{
			"tool": map[string]interface{}{"driver": map[string]interface{}{
				"name":           "ghat",
				"informationUri": "https://github.com/JamesWoolfenden/ghat",
				"version":        version.Version,
				"rules":          rules,
			}},
			"results": results,
		}},
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(log)
}
