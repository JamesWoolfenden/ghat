package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestLineChanges(t *testing.T) {
	before := "a\nuses: x@v1\nc\nd\n"
	after := "new\na\nuses: x@sha # v1\nc\n"
	got := lineChanges("f", before, after)
	want := []Change{
		{File: "f", Line: 1, After: "new"},
		{File: "f", Line: 3, Before: "uses: x@v1", After: "uses: x@sha # v1"},
		{File: "f", Line: 4, Before: "d"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("lineChanges:\n got %+v\nwant %+v", got, want)
	}
	if cs := lineChanges("f", "same\n", "same\n"); len(cs) != 0 {
		t.Errorf("identical text gave changes: %+v", cs)
	}
}

func TestPrintDiffRecordsChanges(t *testing.T) {
	r := NewReport("swot")
	f := &Flags{Report: r}
	f.printDiff("x.yml", "a\nb\n", "a\nc\n")
	if len(r.Changes) != 1 || r.Changes[0].Before != "b" || r.Changes[0].After != "c" || r.Changes[0].Line != 2 {
		t.Errorf("changes = %+v", r.Changes)
	}
}

func TestReportLogWriter(t *testing.T) {
	r := NewReport("swot")
	l := zerolog.New(r.LogWriter())
	l.Info().Msg("chatter")
	l.Warn().Str("file", "a.yml").Str("ref", "x/y").Msg("kept existing pin")
	l.Error().Err(errors.New("boom")).Msg("failed")
	want := []string{"kept existing pin [file=a.yml ref=x/y]", "failed [error=boom]"}
	if !reflect.DeepEqual(r.Warnings, want) {
		t.Errorf("warnings = %q, want %q", r.Warnings, want)
	}
}

func TestRepoResultJSON(t *testing.T) {
	b, err := json.Marshal(RepoResult{Repo: "o/r", Status: "error", Error: errors.New("clone failed"), MovedTags: []string{"a/b@v1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"repo":"o/r"`, `"status":"error"`, `"error":"clone failed"`, `"moved_tags":["a/b@v1"]`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("RepoResult JSON %s missing %s", b, k)
		}
	}
}

func TestAuditReport(t *testing.T) {
	results := []auditResult{
		{source: SourceGHA, label: "a/b", repo: "a/b", bucket: "RISK", checks: []checkResult{{"pin-comment", checkFail, "moved"}, {"alive", checkPass, ""}}},
		{source: SourceGo, label: "x", skipped: "not on GitHub"},
	}
	ar := auditReport(results, []string{"curl | sh"}, nil)
	if len(ar.Dependencies) != 2 || ar.Dependencies[0].Pass != 1 || ar.Dependencies[0].Total != 2 ||
		ar.Dependencies[0].Checks[0].Outcome != "fail" || ar.LocalInstalls[0] != "curl | sh" {
		t.Errorf("audit report = %+v", ar)
	}
	if auditVerdict(results) == nil {
		t.Error("a RISK dependency must fail the audit")
	}
	var buf bytes.Buffer
	r := NewReport("audit")
	r.Audit = ar
	if err := r.WriteJSON(&buf); err != nil || !strings.Contains(buf.String(), `"dependency_sources": []`) {
		t.Errorf("audit JSON: %v\n%s", err, buf.String())
	}
}
