package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var sampleFindings = []PinFinding{
	{File: "a.yml", Line: 3, Kind: KindAction, Ref: "actions/checkout", Tag: "v4", Check: CheckUnpinned, Severity: SeverityError, Detail: "pinned to v4"},
	{File: "a.yml", Line: 0, Kind: KindImage, Ref: "redis@sha256:1", Check: CheckNoTagComment, Severity: SeverityNote},
	{File: "b.yml", Line: 9, Kind: KindAction, Ref: "x/y", Check: CheckTooFresh, Severity: SeverityWarning},
}

func TestFailsAt(t *testing.T) {
	notes := []PinFinding{{Severity: SeverityNote}}
	if FailsAt(notes, SeverityError) || FailsAt(notes, SeverityWarning) || !FailsAt(notes, SeverityNote) {
		t.Error("note-only findings: wrong FailsAt")
	}
	if !FailsAt(sampleFindings, SeverityError) {
		t.Error("error finding must fail at error")
	}
	if FailsAt(nil, SeverityNote) {
		t.Error("no findings must never fail")
	}
}

func TestWriteSARIF(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteSARIF(&buf, sampleFindings); err != nil {
		t.Fatal(err)
	}
	var log struct {
		Version string `json:"version"`
		Runs    []struct {
			Tool struct {
				Driver struct {
					Rules []struct {
						ID                   string            `json:"id"`
						DefaultConfiguration map[string]string `json:"defaultConfiguration"`
					} `json:"rules"`
				} `json:"driver"`
			} `json:"tool"`
			Results []struct {
				RuleID    string `json:"ruleId"`
				Level     string `json:"level"`
				Locations []struct {
					PhysicalLocation struct {
						ArtifactLocation map[string]string `json:"artifactLocation"`
						Region           *struct {
							StartLine int `json:"startLine"`
						} `json:"region"`
					} `json:"physicalLocation"`
				} `json:"locations"`
			} `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(buf.Bytes(), &log); err != nil {
		t.Fatal(err)
	}
	if log.Version != "2.1.0" || len(log.Runs) != 1 {
		t.Fatalf("bad SARIF header: %s", buf.String())
	}
	run := log.Runs[0]
	if len(run.Tool.Driver.Rules) != 3 || len(run.Results) != 3 {
		t.Fatalf("want 3 rules and 3 results, got %d/%d", len(run.Tool.Driver.Rules), len(run.Results))
	}
	r := run.Results[0]
	if r.RuleID != "ghat/unpinned" || r.Level != "error" ||
		r.Locations[0].PhysicalLocation.ArtifactLocation["uri"] != "a.yml" ||
		r.Locations[0].PhysicalLocation.Region.StartLine != 3 {
		t.Errorf("first result = %+v", r)
	}
	if run.Results[1].Locations[0].PhysicalLocation.Region != nil {
		t.Error("line 0 must omit the region (SARIF startLine is >= 1)")
	}
}

func TestReportJSONHasEveryKey(t *testing.T) {
	var buf bytes.Buffer
	if err := NewReport("check").WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"tool": "ghat"`, `"command": "check"`, `"findings": []`, `"changes": []`, `"warnings": []`, `"errors": []`} {
		if !strings.Contains(buf.String(), k) {
			t.Errorf("JSON missing %s:\n%s", k, buf.String())
		}
	}
}

func TestCheckPins_SkipsVendoredAndRelativises(t *testing.T) {
	noNetwork(t)
	dir := t.TempDir()
	for _, p := range []string{".github/workflows/ci.yml", "node_modules/x/.github/workflows/ci.yml"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("jobs:\n  b:\n    steps:\n      - uses: actions/checkout@v4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	fs, err := (&Flags{Directory: "."}).CheckPins(VerifyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].File != ".github/workflows/ci.yml" || fs[0].Check != CheckUnpinned {
		t.Errorf("want one relative unpinned finding outside node_modules, got %+v", fs)
	}
}

func TestCheckPins_VendorAboveRootIsNotSkipped(t *testing.T) {
	noNetwork(t)
	root := filepath.Join(t.TempDir(), "vendor", "repo")
	wf := filepath.Join(root, ".github", "workflows", "ci.yml")
	if err := os.MkdirAll(filepath.Dir(wf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wf, []byte("jobs:\n  b:\n    steps:\n      - uses: actions/checkout@v4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs, err := (&Flags{Directory: root}).CheckPins(VerifyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 {
		t.Errorf("a checkout under a directory named vendor was skipped: %+v", fs)
	}
}
