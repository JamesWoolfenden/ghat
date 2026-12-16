package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func mustHarden(t *testing.T, in string) (string, HardenResult) {
	t.Helper()
	out, res, err := HardenWorkflow([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := yaml.Unmarshal(out, &v); err != nil {
		t.Fatalf("output is not valid YAML: %v\n%s", err, out)
	}
	return string(out), res
}

func TestHardenAddsPersistCredentialsWithoutWith(t *testing.T) {
	in := "on: push\njobs:\n  build:\n    steps:\n      - uses: actions/checkout@abc # v4\n      - run: make\n"
	out, res := mustHarden(t, in)
	want := "      - uses: actions/checkout@abc # v4\n        with:\n          persist-credentials: false\n      - run: make\n"
	if !strings.Contains(out, want) {
		t.Fatalf("got:\n%s", out)
	}
	if len(res.Fixes) != 1 {
		t.Fatalf("fixes = %v", res.Fixes)
	}
}

func TestHardenAddsToExistingWith(t *testing.T) {
	in := "on: push\njobs:\n  build:\n    steps:\n      - name: co\n        uses: actions/checkout@abc\n        with:\n          fetch-depth: 0\n"
	out, _ := mustHarden(t, in)
	if !strings.Contains(out, "        with:\n          persist-credentials: false\n          fetch-depth: 0\n") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestHardenLeavesExistingSettingAlone(t *testing.T) {
	in := "on: push\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@abc\n        with:\n          persist-credentials: true\n"
	out, res := mustHarden(t, in)
	if out != in || len(res.Fixes) != 0 {
		t.Fatalf("must not touch an explicit setting:\n%s %v", out, res)
	}
}

func TestHardenSkipsAndReportsPushingJobs(t *testing.T) {
	for _, step := range []string{"      - run: git push origin HEAD\n", "      - uses: peter-evans/create-pull-request@abc\n"} {
		in := "on: push\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@abc\n" + step
		out, res := mustHarden(t, in)
		if out != in {
			t.Fatalf("pushing job was changed:\n%s", out)
		}
		if len(res.Reports) != 1 {
			t.Fatalf("reports = %v", res.Reports)
		}
	}
}

func TestHardenCacheModeOnReleaseWorkflows(t *testing.T) {
	for _, on := range []string{"on:\n  push:\n    tags: ['v*']\n", "on:\n  release:\n    types: [published]\n"} {
		in := on + "\njobs:\n  b:\n    steps:\n      - run: make\n"
		out, res := mustHarden(t, in)
		if !strings.Contains(out, "cache-mode: none\n\njobs:") || len(res.Fixes) != 1 {
			t.Fatalf("got:\n%s %v", out, res)
		}
	}
	// not a release workflow, or already set
	plain := "on: push\njobs:\n  b:\n    steps:\n      - run: make\n"
	if out, _ := mustHarden(t, plain); strings.Contains(out, "cache-mode") {
		t.Fatal("cache-mode added to a non-release workflow")
	}
	set := "on:\n  release:\n    types: [published]\ncache-mode: read\njobs:\n  b:\n    steps:\n      - run: x\n"
	if out, _ := mustHarden(t, set); out != set {
		t.Fatal("existing cache-mode overwritten")
	}
}

func TestHardenReportsRiskyCacheModeAndReadAll(t *testing.T) {
	in := "on: pull_request_target\ncache-mode: write\npermissions: read-all\njobs:\n  b:\n    steps:\n      - run: gh pr list\n"
	out, res := mustHarden(t, in)
	if out != in || len(res.Reports) != 2 {
		t.Fatalf("out changed or wrong reports: %v", res.Reports)
	}
	in = "on: pull_request\npermissions: read-all\njobs:\n  b:\n    steps:\n      - run: gh pr list\n"
	if _, res = mustHarden(t, in); len(res.Reports) != 1 || !strings.Contains(res.Reports[0], "contents: read") {
		t.Fatalf("reports = %v", res.Reports)
	}
}

func TestHardenPreservesCRLFAndIsIdempotent(t *testing.T) {
	in := strings.ReplaceAll("on: push\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@abc\n", "\n", "\r\n")
	out, _ := mustHarden(t, in)
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") {
		t.Fatalf("mixed line endings: %q", out)
	}
	again, res := mustHarden(t, out)
	if again != out || len(res.Fixes) != 0 {
		t.Fatalf("second run changed things: %v", res.Fixes)
	}
}

func TestHardenNoTrailingNewline(t *testing.T) {
	in := "on: push\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@abc"
	out, _ := mustHarden(t, in)
	if !strings.Contains(out, "persist-credentials: false") {
		t.Fatalf("got %q", out)
	}
}

func TestFlagsHardenWritesAndDryRunDoesNot(t *testing.T) {
	dir := t.TempDir()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(wf, "ci.yml")
	src := "on: push\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@abc\n"
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	f := NewFlags()
	f.Directory = dir
	f.DryRun = true
	if err := f.Action(ActionHarden); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); string(got) != src {
		t.Fatal("dry run modified the file")
	}

	f = NewFlags()
	f.Directory = dir
	if err := f.Action(ActionHarden); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(file)
	if !strings.Contains(string(got), "persist-credentials: false") {
		t.Fatalf("not hardened:\n%s", got)
	}
}

func TestIsVendoredPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/r/.github/workflows/ci.yml":                      false,
		"/r/node_modules/x/.github/workflows/ci.yml":       true,
		"C:\\r\\vendor\\y\\.github\\workflows\\ci.yml":     true,
		"/r/.terraform/modules/m/.github/workflows/ci.yml": true,
		"/r/vendors/.github/workflows/ci.yml":              false,
	} {
		if got := IsVendoredPath("", p); got != want {
			t.Errorf("%s: got %v want %v", p, got, want)
		}
	}
	// Relative to a root, a dependency-named directory above it does not count.
	if IsVendoredPath("/x/vendor/repo", "/x/vendor/repo/.github/workflows/ci.yml") {
		t.Error("repo checked out under vendor/ treated as vendored")
	}
	if !IsVendoredPath("/x/vendor/repo", "/x/vendor/repo/node_modules/a/ci.yml") {
		t.Error("node_modules below the root not treated as vendored")
	}
}

func TestPinDockerAction(t *testing.T) {
	stubImageDigests(t, "sha256:abc123")
	f := NewFlags()
	src := "jobs:\n  a:\n    steps:\n      - uses: docker://alpine:3.19 # old note\n      - uses: docker://ghcr.io/o/i:1.2.3\n      - uses: docker://alpine:3.190\n"

	out := src
	for _, l := range []string{"uses: docker://alpine:3.19 # old note", "uses: docker://ghcr.io/o/i:1.2.3"} {
		parts := strings.SplitN(l, "uses:", 2)
		next, changed := f.pinDockerAction(out, l, parts[1])
		if !changed {
			t.Fatalf("not pinned: %s", l)
		}
		out = next
	}
	for _, want := range []string{
		"- uses: docker://alpine@sha256:abc123 # 3.19\n",
		"- uses: docker://ghcr.io/o/i@sha256:abc123 # 1.2.3\n",
		"- uses: docker://alpine:3.190\n", // a longer tag sharing a prefix is untouched
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestPinDockerActionLeavesPinnedAndSuppressed(t *testing.T) {
	stubImageDigests(t, "sha256:abc123")
	f := NewFlags()
	for _, l := range []string{
		"uses: docker://alpine@sha256:def",
		"uses: docker://alpine:3.19 # ghat:suppress",
		`uses: "docker://alpine:3.19"`,
	} {
		parts := strings.SplitN(l, "uses:", 2)
		if out, changed := f.pinDockerAction(l, l, parts[1]); changed || out != l {
			t.Errorf("should be untouched: %s -> %s", l, out)
		}
	}
}

func TestHardenNarrowsReadAllWhenContentsOnly(t *testing.T) {
	in := "on: push\npermissions: read-all # broad\njobs:\n  b:\n    steps:\n      - uses: actions/checkout@abc\n        with:\n          persist-credentials: false\n      - uses: actions/setup-go@abc\n      - run: go test ./...\n"
	out, res := mustHarden(t, in)
	if !strings.Contains(out, "permissions: # broad\n  contents: read\njobs:") {
		t.Fatalf("got:\n%s", out)
	}
	if len(res.Fixes) != 1 || len(res.Reports) != 0 {
		t.Fatalf("res = %+v", res)
	}
}

func TestHardenNarrowsReadAllBeforeJobsWithCacheMode(t *testing.T) {
	in := "on:\n  push:\n    tags: ['v*']\npermissions: read-all\njobs:\n  b:\n    steps:\n      - run: echo hi\n"
	out, _ := mustHarden(t, in)
	if !strings.Contains(out, "permissions:\n  contents: read\ncache-mode: none\n") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestHardenKeepsReadAllWhenTokenOrUnknownAction(t *testing.T) {
	for name, steps := range map[string]string{
		"gh cli":     "      - run: gh pr list\n",
		"token":      "      - run: echo\n        env:\n          T: ${{ secrets.GITHUB_TOKEN }}\n",
		"3rd party":  "      - uses: some/action@abc\n",
		"github.api": "      - run: curl https://api.github.com/repos/x/y\n",
	} {
		in := "on: push\npermissions: read-all\njobs:\n  b:\n    steps:\n" + steps
		out, res := mustHarden(t, in)
		if out != in || len(res.Fixes) != 0 || len(res.Reports) != 1 {
			t.Errorf("%s: must report and not rewrite:\n%s %+v", name, out, res)
		}
	}
}

func TestHardenKeepsReadAllForReusableWorkflowJob(t *testing.T) {
	in := "on: push\npermissions: read-all\njobs:\n  b:\n    uses: org/repo/.github/workflows/x.yml@abc\n"
	out, res := mustHarden(t, in)
	if out != in || len(res.Reports) != 1 {
		t.Fatalf("got:\n%s %+v", out, res)
	}
}

const releaseHead = "on:\n  push:\n    tags: ['v*']\ncache-mode: none\njobs:\n  rel:\n    steps:\n"

func TestHardenSetupGoCacheOffOnRelease(t *testing.T) {
	in := releaseHead + "      - uses: actions/setup-go@abc # v5\n      - run: go build\n"
	out, res := mustHarden(t, in)
	want := "      - uses: actions/setup-go@abc # v5\n        with:\n          cache: false\n      - run: go build\n"
	if !strings.Contains(out, want) {
		t.Fatalf("got:\n%s", out)
	}
	if !strings.Contains(strings.Join(res.Fixes, "\n"), "setup-go") {
		t.Fatalf("fixes = %v", res.Fixes)
	}
}

func TestHardenSetupGoRewritesExplicitCache(t *testing.T) {
	in := releaseHead + "      - uses: actions/setup-go@abc\n        with:\n          go-version: '1.22'\n          cache: true\n"
	out, _ := mustHarden(t, in)
	if !strings.Contains(out, "          go-version: '1.22'\n          cache: false\n") || strings.Contains(out, "cache: true") {
		t.Fatalf("got:\n%s", out)
	}
	in = releaseHead + "      - uses: actions/setup-go@abc\n        with:\n          cache: false\n"
	if out, res := mustHarden(t, in); out != in || len(res.Fixes) != 0 {
		t.Fatalf("an explicit cache: false must be left alone:\n%s %v", out, res)
	}
}

func TestHardenSetupNodeAddsPackageManagerCache(t *testing.T) {
	in := releaseHead + "      - uses: actions/setup-node@abc\n        with:\n          node-version: 22\n          cache: npm\n"
	out, res := mustHarden(t, in)
	if !strings.Contains(out, "        with:\n          package-manager-cache: false\n          node-version: 22\n          cache: npm\n") {
		t.Fatalf("got:\n%s", out)
	}
	if !strings.Contains(strings.Join(res.Reports, "\n"), "setup-node cache: npm") {
		t.Fatalf("an explicit cache: must be reported, not removed: %v", res.Reports)
	}
}

func TestHardenReportsPythonAndJavaCache(t *testing.T) {
	in := releaseHead + "      - uses: actions/setup-python@abc\n        with:\n          cache: pip\n      - uses: actions/setup-java@abc\n        with:\n          cache: maven\n      - uses: actions/setup-python@abc\n"
	out, res := mustHarden(t, in)
	if out != in || len(res.Fixes) != 0 {
		t.Fatalf("python and java caches are opt-in: report, never rewrite:\n%s %v", out, res.Fixes)
	}
	if len(res.Reports) != 2 {
		t.Fatalf("reports = %v", res.Reports)
	}
}

func TestHardenLeavesCachesAloneOutsideReleaseWorkflows(t *testing.T) {
	in := "on: pull_request\njobs:\n  t:\n    steps:\n      - uses: actions/setup-go@abc\n      - uses: actions/setup-node@abc\n"
	out, res := mustHarden(t, in)
	if out != in || len(res.Fixes) != 0 {
		t.Fatalf("caches help non-release workflows:\n%s %v", out, res.Fixes)
	}
}

func TestHardenCacheFallbackIsIdempotent(t *testing.T) {
	in := releaseHead + "      - uses: actions/setup-go@abc\n      - uses: actions/setup-node@abc\n        with:\n          node-version: 22\n"
	once, _ := mustHarden(t, in)
	twice, res := mustHarden(t, once)
	if once != twice || len(res.Fixes) != 0 {
		t.Fatalf("second run must change nothing:\n%s\n---\n%s", once, twice)
	}
}

const dispatchHead = "on:\n  workflow_dispatch:\n  push:\n    branches: [main]\njobs:\n"

func TestHardenJobCacheModeOnDispatchPublisher(t *testing.T) {
	in := dispatchHead +
		"  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: go test ./...\n" +
		"  publish:\n    runs-on: ubuntu-latest\n    steps:\n      - run: npm publish\n"
	out, res := mustHarden(t, in)
	if !strings.Contains(out, "  publish:\n    cache-mode: none\n    runs-on: ubuntu-latest\n") {
		t.Fatalf("the publishing job must get a job-level cache-mode: none as its first key:\n%s", out)
	}
	if strings.Contains(out, "  test:\n    cache-mode") || strings.Count(out, "cache-mode") != 1 {
		t.Fatalf("only the publishing job may change:\n%s", out)
	}
	if !strings.Contains(strings.Join(res.Fixes, "\n"), `job "publish": set cache-mode: none`) {
		t.Fatalf("fixes = %v", res.Fixes)
	}
	if again, res2 := mustHarden(t, out); again != out || len(res2.Fixes) != 0 {
		t.Fatalf("a second run must change nothing:\n%s\n%v", again, res2.Fixes)
	}
}

func TestHardenJobCacheModeRecognisesPublishers(t *testing.T) {
	publishes := map[string]string{
		"docker push":       "      - uses: docker/build-push-action@abc\n        with:\n          push: true\n",
		"goreleaser action": "      - uses: goreleaser/goreleaser-action@abc\n",
		"pypi action":       "      - uses: pypa/gh-action-pypi-publish@abc\n",
		"vsce":              "      - run: npx vsce publish\n",
		"twine":             "      - run: twine upload dist/*\n",
		"gh release":        "      - run: gh release create v1\n",
		"gh release upload": "      - run: gh release upload v1 dist/*\n",
		"cargo":             "      - run: cargo publish\n",
		"docker push (cmd)": "      - run: docker push ghcr.io/o/r\n",
	}
	for name, step := range publishes {
		in := dispatchHead + "  job:\n    runs-on: ubuntu-latest\n    steps:\n" + step
		if out, _ := mustHarden(t, in); !strings.Contains(out, "  job:\n    cache-mode: none\n") {
			t.Errorf("%s: a publishing job was not given cache-mode:\n%s", name, out)
		}
	}
	quiet := map[string]string{
		"docker build only":    "      - uses: docker/build-push-action@abc\n        with:\n          push: false\n",
		"docker no push key":   "      - uses: docker/build-push-action@abc\n",
		"plain build and test": "      - run: go build ./... && go test ./...\n",
		"npm install":          "      - run: npm ci && npm test\n",
	}
	for name, step := range quiet {
		in := dispatchHead + "  job:\n    runs-on: ubuntu-latest\n    steps:\n" + step
		if out, _ := mustHarden(t, in); strings.Contains(out, "cache-mode") {
			t.Errorf("%s: a job that does not publish was changed:\n%s", name, out)
		}
	}
}

func TestHardenJobCacheModeLeavesOtherWorkflowsAndSettingsAlone(t *testing.T) {
	publish := "  publish:\n    runs-on: ubuntu-latest\n    steps:\n      - run: npm publish\n"
	cases := map[string]string{
		"no workflow_dispatch": "on:\n  push:\n    branches: [main]\njobs:\n" + publish,
		"job sets its own":     dispatchHead + "  publish:\n    cache-mode: write\n    runs-on: ubuntu-latest\n    steps:\n      - run: npm publish\n",
		// a release workflow is covered by the top-level setting, not per job
		"release workflow": "on:\n  workflow_dispatch:\n  release:\n    types: [published]\njobs:\n" + publish,
	}
	for name, in := range cases {
		out, _ := mustHarden(t, in)
		if name == "release workflow" {
			if strings.Contains(out, "  publish:\n    cache-mode") || !strings.Contains(out, "cache-mode: none\n\njobs:") {
				t.Errorf("%s: want the top-level setting only:\n%s", name, out)
			}
			continue
		}
		if out != in {
			t.Errorf("%s: the workflow was changed:\n%s", name, out)
		}
	}
}

func TestHardenJobCacheModeFlowStyleJobIsReported(t *testing.T) {
	in := dispatchHead + "  publish: {runs-on: ubuntu-latest, steps: [{run: npm publish}]}\n"
	out, res := mustHarden(t, in)
	if out != in {
		t.Fatalf("a flow-style job must be left exactly as written:\n%s", out)
	}
	if !strings.Contains(strings.Join(res.Reports, "\n"), "flow style") {
		t.Fatalf("reports = %v", res.Reports)
	}
}
