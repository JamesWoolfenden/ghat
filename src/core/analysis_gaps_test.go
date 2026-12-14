package core

import (
	"reflect"
	"testing"
)

func TestAnalyzeWorkflowPRHeadFetchInShell(t *testing.T) {
	a := AnalyzeWorkflow("t.yml", []byte(`on: pull_request_target
jobs:
  build:
    steps:
      - run: gh pr checkout ${{ github.event.pull_request.number }}
      - run: python3 build.py
      - uses: ./.github/actions/setup
  fetch:
    steps:
      - run: git fetch origin pull/${{ github.event.number }}/head:pr && git checkout pr
      - run: make
  safe:
    steps:
      - uses: actions/checkout@v4
      - run: make
      - uses: ./.github/actions/setup
`))
	runs := map[string]RunStepAnalysis{}
	for _, r := range a.RunSteps {
		runs[r.Job+":"+r.Run] = r
	}
	if r := runs["build:gh pr checkout ${{ github.event.pull_request.number }}"]; !r.ChecksOutPRHead || r.AfterPRHeadCheckout {
		t.Errorf("gh pr checkout: %+v", r)
	}
	if r := runs["build:python3 build.py"]; !r.AfterPRHeadCheckout {
		t.Errorf("step after gh pr checkout: %+v", r)
	}
	if r := runs["fetch:make"]; !r.AfterPRHeadCheckout {
		t.Errorf("step after git fetch pull/: %+v", r)
	}
	if r := runs["safe:make"]; r.AfterPRHeadCheckout {
		t.Errorf("plain checkout must not count: %+v", r)
	}
	jobs := map[string]JobAnalysis{}
	for _, j := range a.Jobs {
		jobs[j.Name] = j
	}
	if !jobs["build"].LocalActionAfterPRHeadCheckout || jobs["safe"].LocalActionAfterPRHeadCheckout {
		t.Errorf("LocalActionAfterPRHeadCheckout: build=%v safe=%v", jobs["build"].LocalActionAfterPRHeadCheckout, jobs["safe"].LocalActionAfterPRHeadCheckout)
	}
}

func TestAnalyzeWorkflowJobSecrets(t *testing.T) {
	a := AnalyzeWorkflow("t.yml", []byte(`on: push
jobs:
  deploy:
    env:
      AWS_KEY: ${{ secrets.AWS_KEY }}
    steps:
      - run: echo "${{ secrets['NPM_TOKEN'] }}" > .npmrc
      - uses: actions/github-script@v7
        with:
          github-token: ${{ secrets.GITHUB_TOKEN }}
          script: core.info('${{ secrets.AWS_KEY }}')
  call:
    uses: org/repo/.github/workflows/x.yml@main
    secrets: inherit
  plain:
    steps:
      - run: make
`))
	got := map[string][]string{}
	for _, j := range a.Jobs {
		got[j.Name] = j.Secrets
	}
	if !reflect.DeepEqual(got["deploy"], []string{"AWS_KEY", "NPM_TOKEN"}) {
		t.Errorf("deploy secrets = %v (GITHUB_TOKEN must be left out)", got["deploy"])
	}
	if !reflect.DeepEqual(got["call"], []string{"inherit"}) || got["plain"] != nil {
		t.Errorf("call=%v plain=%v", got["call"], got["plain"])
	}
}

func TestAnalyzeMCPConfig(t *testing.T) {
	cfg := []byte(`{
  // editors allow comments
  "mcpServers": {
    "fs": { "command": "npx", "args": ["-y", "@modelcontextprotocol/server-filesystem"], "env": { "TOKEN": "ghp_literal", "REF": "${GH_TOKEN}" } },
    "pinned": { "command": "npx", "args": ["-y", "some-server@1.2.3"] },
    "remote": { "type": "sse", "url": "http://0.0.0.0:8080/sse" },
    "gemini": { "httpUrl": "https://mcp.example.com/mcp", "headers": { "Authorization": "Bearer ${input:tok}" } },
  }
}`)
	got := AnalyzeMCPConfig(cfg)
	by := map[string]MCPServerAnalysis{}
	for _, s := range got {
		by[s.Name] = s
	}
	if len(got) != 4 {
		t.Fatalf("servers = %d, want 4: %+v", len(got), got)
	}
	if s := by["fs"]; s.Transport != "stdio" || s.Runner != "npx" || s.MutableRef == "" || s.Env["TOKEN"] != "ghp_literal" || s.Line != 4 {
		t.Errorf("fs: %+v", s)
	}
	if s := by["pinned"]; s.MutableRef != "" || s.Runner != "" {
		t.Errorf("pinned: %+v", s)
	}
	if s := by["remote"]; s.Transport != "sse" || s.URL != "http://0.0.0.0:8080/sse" {
		t.Errorf("remote: %+v", s)
	}
	if s := by["gemini"]; s.Transport != "http" || s.Headers["Authorization"] == "" {
		t.Errorf("gemini: %+v", s)
	}
	vscode := AnalyzeMCPConfig([]byte(`{"servers": {"x": {"type": "http", "url": "http://localhost:3000"}}, "inputs": []}`))
	if len(vscode) != 1 || vscode[0].Key != "servers" || vscode[0].Transport != "http" {
		t.Errorf("vscode: %+v", vscode)
	}
	if !IsMCPConfig(".vscode/mcp.json") || IsMCPConfig("node_modules/x/.mcp.json") {
		t.Error("IsMCPConfig")
	}
}

// HasDangerousTrigger (holden HLD_CI_008) now uses ChecksOutPRHead on
// pull_request_target, so head_ref and gh pr checkout count, not only
// ref: ${{ github.event.pull_request... }}.
func TestAnalyzeWorkflowDangerousTriggerWidened(t *testing.T) {
	for name, wf := range map[string]string{
		"head_ref":  "on: pull_request_target\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@v4\n        with:\n          ref: ${{ github.head_ref }}\n",
		"gh pr":     "on: pull_request_target\njobs:\n  b:\n    steps:\n      - run: gh pr checkout 1\n",
		"fork repo": "on: pull_request_target\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@v4\n        with:\n          repository: ${{ github.event.pull_request.head.repo.full_name }}\n",
	} {
		if a := AnalyzeWorkflow("t.yml", []byte(wf)); !a.HasDangerousTrigger || a.DangerousTriggerLine == 0 {
			t.Errorf("%s: HasDangerousTrigger=%v line=%d", name, a.HasDangerousTrigger, a.DangerousTriggerLine)
		}
	}
	safe := "on: pull_request\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@v4\n        with:\n          ref: ${{ github.head_ref }}\n"
	if a := AnalyzeWorkflow("t.yml", []byte(safe)); a.HasDangerousTrigger {
		t.Error("pull_request (not _target) must not count")
	}
}

func TestAnalyzeWorkflowDangerousTriggerScalarAndListOn(t *testing.T) {
	for _, on := range []string{"on: pull_request_target", "on: [pull_request_target]"} {
		wf := on + "\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@v4\n        with:\n          ref: ${{ github.event.pull_request.head.sha }}\n"
		if a := AnalyzeWorkflow("t.yml", []byte(wf)); !a.HasDangerousTrigger {
			t.Errorf("%q: the classic pwn request must be flagged", on)
		}
	}
}

// ScriptOutputRefs separates the vulnerable form (output in the script) from
// the safe one (output passed through env:); ScriptUntrusted catches direct
// injection into github-script.
func TestAnalyzeWorkflowScriptOutputRefs(t *testing.T) {
	a := AnalyzeWorkflow("t.yml", []byte(`on: issue_comment
jobs:
  j:
    steps:
      - id: parse
        env:
          BODY: ${{ github.event.comment.body }}
        run: echo "n=$(echo "$BODY" | awk '{print $3}')" >> $GITHUB_OUTPUT
      - run: ./test.sh "${{ steps.parse.outputs.n }}"
      - env:
          N: ${{ steps.parse.outputs.n }}
        run: ./test.sh "$N"
      - uses: actions/github-script@v7
        with:
          script: core.info("${{ github.event.comment.body }}")
`))
	var vuln, safe RunStepAnalysis
	for _, r := range a.RunSteps {
		switch r.Run {
		case `./test.sh "${{ steps.parse.outputs.n }}"`:
			vuln = r
		case `./test.sh "$N"`:
			safe = r
		}
	}
	if !reflect.DeepEqual(vuln.ScriptOutputRefs, []string{"steps.parse.outputs.n"}) {
		t.Errorf("vulnerable step ScriptOutputRefs = %v", vuln.ScriptOutputRefs)
	}
	if safe.ScriptOutputRefs != nil || len(safe.OutputRefs) != 1 {
		t.Errorf("env-passed step: ScriptOutputRefs=%v OutputRefs=%v", safe.ScriptOutputRefs, safe.OutputRefs)
	}
	var gs StepAnalysis
	for _, st := range a.Steps {
		if st.Action == "actions/github-script" {
			gs = st
		}
	}
	if gs.ScriptUntrusted != "github.event.comment.body" {
		t.Errorf("github-script ScriptUntrusted = %q", gs.ScriptUntrusted)
	}
}
