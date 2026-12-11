package core

import (
	"reflect"
	"testing"
)

func jobByName(t *testing.T, a WorkflowAnalysis, name string) JobAnalysis {
	t.Helper()
	for _, j := range a.Jobs {
		if j.Name == name {
			return j
		}
	}
	t.Fatalf("job %q not found", name)
	return JobAnalysis{}
}

func TestAnalyzeWorkflowStepJobAndWith(t *testing.T) {
	wf := `on: push
permissions: read-all
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: docker://alpine:3.20
      - uses: docker://alpine@sha256:0000000000000000000000000000000000000000000000000000000000000000
  release:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
      - run: git push origin HEAD
`
	a := AnalyzeWorkflow("ci.yml", []byte(wf))
	if !a.IsReadAll {
		t.Error("IsReadAll: want true")
	}
	if len(a.Steps) != 2 {
		t.Fatalf("Steps: want 2 (docker:// excluded), got %d", len(a.Steps))
	}
	if a.Steps[0].Job != "build" || a.Steps[0].With["persist-credentials"] != "false" {
		t.Errorf("step 0: got job %q with %v", a.Steps[0].Job, a.Steps[0].With)
	}
	if a.Steps[1].Job != "release" || a.Steps[1].With != nil {
		t.Errorf("step 1: got job %q with %v", a.Steps[1].Job, a.Steps[1].With)
	}
	if len(a.DockerSteps) != 2 || a.DockerSteps[0].IsDigestPinned || !a.DockerSteps[1].IsDigestPinned || a.DockerSteps[0].Job != "build" {
		t.Errorf("DockerSteps: got %+v", a.DockerSteps)
	}
	if jobByName(t, a, "build").Pushes || !jobByName(t, a, "release").Pushes {
		t.Error("Pushes: want build=false release=true")
	}
}

func TestAnalyzeWorkflowFloatingInputs(t *testing.T) {
	cases := []struct {
		action string
		with   map[string]string
		want   []string
	}{
		{"goreleaser/goreleaser-action", nil, []string{"version (unset)"}},
		{"goreleaser/goreleaser-action", map[string]string{"version": "~> v2"}, []string{"version=~> v2"}},
		{"goreleaser/goreleaser-action", map[string]string{"version": "v2.12.0"}, nil},
		{"actions/setup-go", map[string]string{"go-version": "stable"}, []string{"go-version=stable"}},
		{"actions/setup-go", map[string]string{"go-version": "1.22"}, nil},
		{"actions/setup-go", map[string]string{"go-version": "1.22.x"}, []string{"go-version=1.22.x"}},
		{"actions/setup-go", nil, nil},
		{"actions/setup-node", map[string]string{"node-version": "lts/*"}, []string{"node-version=lts/*"}},
		{"hashicorp/setup-terraform", nil, []string{"terraform_version (unset)"}},
		{"hashicorp/setup-terraform", map[string]string{"terraform_version": "1.9.8"}, nil},
		{"golangci/golangci-lint-action", map[string]string{"version-file": ".golangci-version"}, nil},
		{"anchore/sbom-action/download-syft", nil, nil},
		{"anchore/sbom-action/download-syft", map[string]string{"syft-version": "latest"}, []string{"syft-version=latest"}},
		{"actions/setup-go", map[string]string{"go-version": "${{ matrix.go }}"}, nil},
		{"zizmorcore/zizmor-action", nil, []string{"version (unset)"}},
		{"zizmorcore/zizmor-action", map[string]string{"version": "1.33.1"}, nil},
		{"actions/checkout", nil, nil},
	}
	for _, c := range cases {
		if got := floatingInputs(c.action, c.with); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %v: got %v, want %v", c.action, c.with, got, c.want)
		}
	}
}

func TestAnalyzeWorkflowReleaseChainAndCacheMode(t *testing.T) {
	wf := `on:
  workflow_dispatch:
jobs:
  test:
    steps:
      - run: make test
  build:
    steps:
      - uses: actions/upload-artifact@v4
  package:
    needs: build
    steps:
      - uses: actions/download-artifact@v4
      - uses: actions/upload-artifact@v4
  publish:
    needs: [package, test]
    cache-mode: none
    steps:
      - uses: actions/download-artifact@v4
      - run: gh release upload v1 dist.tgz
  deploy:
    permissions:
      id-token: write
    steps:
      - run: ./deploy.sh
`
	a := AnalyzeWorkflow("dispatch.yml", []byte(wf))
	for name, want := range map[string]bool{"test": false, "build": true, "package": true, "publish": true, "deploy": true} {
		if got := jobByName(t, a, name).IsReleaseJob; got != want {
			t.Errorf("%s IsReleaseJob: got %v want %v", name, got, want)
		}
	}
	p := jobByName(t, a, "publish")
	if !p.Publishes || p.CacheMode != "none" || p.EffectiveCacheMode != "none" || !p.CacheModeDeterminable {
		t.Errorf("publish: got %+v", p)
	}
	if b := jobByName(t, a, "build"); b.EffectiveCacheMode != "default" || !b.UploadsArtifact {
		t.Errorf("build: got %+v", b)
	}
	if !reflect.DeepEqual(jobByName(t, a, "publish").Needs, []string{"package", "test"}) {
		t.Errorf("publish Needs: got %v", p.Needs)
	}
}

func TestAnalyzeWorkflowTriggersAndCacheModeEdges(t *testing.T) {
	a := AnalyzeWorkflow("t.yml", []byte(`on:
  pull_request_target:
  push:
    tags: ["v*"]
cache-mode: write
jobs:
  a:
    steps:
      - run: echo
  b:
    cache-mode: ${{ github.event_name == 'push' && 'none' || 'read' }}
    steps:
      - run: echo
`))
	if !reflect.DeepEqual(a.Triggers, []string{"pull_request_target", "push"}) || !a.HasLowTrustTrigger || !a.IsReleaseWorkflow || a.CacheMode != "write" {
		t.Errorf("workflow: triggers %v lowTrust %v release %v cache %q", a.Triggers, a.HasLowTrustTrigger, a.IsReleaseWorkflow, a.CacheMode)
	}
	if j := jobByName(t, a, "a"); j.EffectiveCacheMode != "write" || !j.IsReleaseJob {
		t.Errorf("a: got %+v", j)
	}
	if j := jobByName(t, a, "b"); j.EffectiveCacheMode != "expression" || j.CacheModeDeterminable {
		t.Errorf("b: got %+v", j)
	}

	c := AnalyzeWorkflow("call.yml", []byte("on: workflow_call\njobs:\n  x:\n    steps:\n      - run: npm publish\n"))
	if j := jobByName(t, c, "x"); j.EffectiveCacheMode != "inherited" || j.CacheModeDeterminable || !j.IsReleaseJob {
		t.Errorf("workflow_call job: got %+v", j)
	}
}
