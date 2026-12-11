package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/jameswoolfenden/ghat/src/version"
	"github.com/sergi/go-diff/diffmatchpatch"
)

// Report is the JSON envelope every command writes with --json: one document
// on stdout, whatever the command. Keys are always present.
type Report struct {
	Tool     string       `json:"tool"`
	Version  string       `json:"version"`
	Command  string       `json:"command"`
	Findings []PinFinding `json:"findings"`
	Changes  []Change     `json:"changes"`
	Warnings []string     `json:"warnings"`
	Errors   []string     `json:"errors"`
	// Repos is set by org, one entry per repository.
	Repos []RepoResult `json:"repos,omitempty"`
	// Audit is set by audit.
	Audit *AuditReport `json:"audit,omitempty"`

	mu sync.Mutex
}

// Change is one rewritten line. Line is the line in the new file; for a
// deleted line it is the line it had in the old file and After is empty.
type Change struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// NewReport returns an empty report for command.
func NewReport(command string) *Report {
	return &Report{
		Tool: "ghat", Version: version.Version, Command: command,
		Findings: []PinFinding{}, Changes: []Change{}, Warnings: []string{}, Errors: []string{},
	}
}

// WriteJSON writes r as indented JSON.
func (r *Report) WriteJSON(w io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(r)
}

// AddError records a failure.
func (r *Report) AddError(msg string) {
	if r == nil || msg == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Errors = append(r.Errors, msg)
}

// AddFindings records findings.
func (r *Report) AddFindings(fs ...PinFinding) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Findings = append(r.Findings, fs...)
}

// addChanges records the line-level difference between before and after.
func (r *Report) addChanges(file, before, after string) {
	cs := lineChanges(displayPath(file), before, after)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Changes = append(r.Changes, cs...)
}

// lineChanges diffs two texts line by line. A run of deleted lines followed
// by inserted lines is paired up as changed lines.
func lineChanges(file, before, after string) []Change {
	dmp := diffmatchpatch.New()
	a, b, lines := dmp.DiffLinesToChars(before, after)
	diffs := dmp.DiffCharsToLines(dmp.DiffMain(a, b, false), lines)

	var out []Change
	oldLine, newLine := 1, 1
	split := func(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

	for i := 0; i < len(diffs); i++ {
		d := diffs[i]
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			n := strings.Count(d.Text, "\n")
			oldLine += n
			newLine += n
		case diffmatchpatch.DiffDelete:
			del := split(d.Text)
			var ins []string
			if i+1 < len(diffs) && diffs[i+1].Type == diffmatchpatch.DiffInsert {
				ins = split(diffs[i+1].Text)
				i++
			}
			for j := 0; j < len(del) || j < len(ins); j++ {
				c := Change{File: file}
				if j < len(del) {
					c.Before = del[j]
				}
				if j < len(ins) {
					c.After, c.Line = ins[j], newLine+j
				} else {
					c.Line = oldLine + j
				}
				out = append(out, c)
			}
			oldLine += len(del)
			newLine += len(ins)
		case diffmatchpatch.DiffInsert:
			for j, l := range split(d.Text) {
				out = append(out, Change{File: file, Line: newLine + j, After: l})
			}
			newLine += len(split(d.Text))
		}
	}
	return out
}

// LogWriter returns a writer for zerolog's JSON output that records every
// warning and error log line in the report, keeping its fields, so --json
// carries what the console log would have said.
func (r *Report) LogWriter() io.Writer { return reportLogWriter{r} }

type reportLogWriter struct{ r *Report }

func (w reportLogWriter) Write(p []byte) (int, error) {
	for _, line := range bytes.Split(bytes.TrimSpace(p), []byte("\n")) {
		var ev map[string]interface{}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		level, _ := ev["level"].(string)
		if level != "warn" && level != "error" && level != "fatal" {
			continue
		}
		msg, _ := ev["message"].(string)
		var fields []string
		for k, v := range ev {
			if k == "level" || k == "message" || k == "time" {
				continue
			}
			fields = append(fields, fmt.Sprintf("%s=%v", k, v))
		}
		sort.Strings(fields)
		if len(fields) > 0 {
			msg += " [" + strings.Join(fields, " ") + "]"
		}
		w.r.mu.Lock()
		w.r.Warnings = append(w.r.Warnings, msg)
		w.r.mu.Unlock()
	}
	return len(p), nil
}

// AuditReport is audit's part of the --json report.
type AuditReport struct {
	Dependencies  []AuditEntry `json:"dependencies"`
	LocalInstalls []string     `json:"local_unpinned_installs"`
	Sources       []string     `json:"dependency_sources"`
}

// AuditEntry is one audited dependency.
type AuditEntry struct {
	Source   string       `json:"source"`
	Label    string       `json:"label"`
	Repo     string       `json:"repo,omitempty"`
	Bucket   string       `json:"bucket,omitempty"`
	Skipped  string       `json:"skipped,omitempty"`
	Pass     int          `json:"pass"`
	Total    int          `json:"total"`
	Checks   []AuditCheck `json:"checks,omitempty"`
	Unpinned []string     `json:"unpinned,omitempty"`
}

// AuditCheck is one check's outcome for one dependency.
type AuditCheck struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"` // pass, fail, skip
	Detail  string `json:"detail,omitempty"`
}
