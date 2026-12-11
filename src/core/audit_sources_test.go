package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func findings(t *testing.T, path, body string, extra ...string) []sourceFinding {
	t.Helper()
	return findDependencySources(path, []byte(body), allowedHostSet(extra))
}

func TestLockResolvedFlagsForeignHosts(t *testing.T) {
	lock := `{"lockfileVersion":3,"packages":{
	 "":{"name":"x"},
	 "node_modules/a":{"resolved":"https://registry.npmjs.org/a/-/a-1.0.0.tgz"},
	 "node_modules/b":{"resolved":"https://evil.example.com/b-1.0.0.tgz"},
	 "node_modules/c":{"resolved":"https://evil.example.com/c-1.0.0.tgz"},
	 "node_modules/d":{"resolved":"git+ssh://git@github.com/o/d.git#abc"}}}`
	got := findings(t, "package-lock.json", lock)
	if len(got) != 2 {
		t.Fatalf("got %v", got)
	}
	var joined string
	for _, g := range got {
		joined += g.String() + "\n"
		if !g.Risk {
			t.Errorf("foreign host must be RISK: %v", g)
		}
	}
	if !strings.Contains(joined, "2 package(s) resolve from evil.example.com") {
		t.Errorf("hosts should be grouped:\n%s", joined)
	}
}

func TestLockResolvedAllowlistAndV1(t *testing.T) {
	v1 := `{"lockfileVersion":1,"dependencies":{"a":{"resolved":"https://artifactory.corp/a.tgz","dependencies":{"b":{"resolved":"https://artifactory.corp/b.tgz"}}}}}`
	if got := findings(t, "package-lock.json", v1); len(got) != 1 || !strings.Contains(got[0].Msg, "2 package(s)") {
		t.Fatalf("v1 nested deps: %v", got)
	}
	if got := findings(t, "package-lock.json", v1, "https://artifactory.corp/"); len(got) != 0 {
		t.Fatalf("allowlisted host still flagged: %v", got)
	}
}

func TestPackageSpecs(t *testing.T) {
	pkg := `{"dependencies":{"ok":"^1.2.3","local":"file:../lib","gh":"github:o/r","short":"o/r#main","web":"https://x.example/t.tgz","alias":"npm:other@1"},"devDependencies":{"g":"git+https://github.com/o/r.git"}}`
	got := findings(t, "package.json", pkg)
	risk, info := 0, 0
	for _, g := range got {
		if g.Risk {
			risk++
		} else {
			info++
		}
	}
	if risk != 4 || info != 1 {
		t.Fatalf("risk=%d info=%d: %v", risk, info, got)
	}
}

func TestGoReplaces(t *testing.T) {
	mod := "module m\n\ngo 1.22\n\nreplace (\n\tgithub.com/a/b => ../b\n\tgithub.com/c/d v1.0.0 => github.com/fork/d v1.0.1\n)\n"
	got := findings(t, "go.mod", mod)
	if len(got) != 2 || got[0].Risk || !got[1].Risk {
		t.Fatalf("local path is info, a different module is RISK: %v", got)
	}
}

func TestIndexAndRegistryLines(t *testing.T) {
	req := "requests==2.0\n--index-url https://pypi.org/simple\n--extra-index-url https://evil.example/simple\r\n-i=https://pypi.org/simple\n"
	got := findings(t, "requirements.txt", req)
	if len(got) != 1 || !strings.Contains(got[0].Msg, "line 3") {
		t.Fatalf("got %v", got)
	}
	npmrc := "registry=https://registry.npmjs.org/\n@acme:registry=https://npm.evil.example/\n"
	if got := findings(t, ".npmrc", npmrc); len(got) != 1 || !got[0].Risk {
		t.Fatalf("npmrc: %v", got)
	}
}

func TestUnrelatedFilesAndBadInputIgnored(t *testing.T) {
	if got := findings(t, "README.md", "replace x => y"); got != nil {
		t.Fatal("unrelated file scanned")
	}
	for _, p := range []string{"package-lock.json", "package.json", "go.mod"} {
		if got := findings(t, p, "{not valid"); len(got) != 0 {
			t.Fatalf("%s: %v", p, got)
		}
	}
}

func TestScanDependencySourcesSkipsVendored(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) string {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	bad := `{"dependencies":{"x":"github:o/r"}}`
	f := NewFlags()
	f.Directory = dir
	f.Entries = []string{write("package.json", bad), write("node_modules/dep/package.json", bad)}
	got := f.scanDependencySources()
	if len(got) != 1 || got[0].File != "package.json" {
		t.Fatalf("got %v", got)
	}
}
