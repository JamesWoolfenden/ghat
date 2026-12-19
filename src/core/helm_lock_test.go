package core

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	hexA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hexB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	hexC = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func writeLock(t *testing.T, root string, content []byte) {
	t.Helper()
	p := filepath.Join(root, HelmLockFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHelmLock_RoundTrip(t *testing.T) {
	l := &HelmLock{}
	l.Set(HelmLockEntry{Repository: "https://z.io", Chart: "z", Version: "1.0.0", Digest: hexC})
	l.Set(HelmLockEntry{Repository: "https://a.io", Chart: "b", Version: "1.0.0", Digest: hexB})
	l.Set(HelmLockEntry{Repository: "https://a.io", Chart: "a", Version: "2.0.0", Digest: hexA})
	if !l.dirty {
		t.Fatal("dirty not set")
	}
	root := t.TempDir()
	r, err := l.Render()
	if err != nil {
		t.Fatal(err)
	}
	writeLock(t, root, r)
	got, err := LoadHelmLock(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []HelmLockEntry{
		{Repository: "https://a.io", Chart: "a", Version: "2.0.0", Digest: hexA},
		{Repository: "https://a.io", Chart: "b", Version: "1.0.0", Digest: hexB},
		{Repository: "https://z.io", Chart: "z", Version: "1.0.0", Digest: hexC},
	}
	if !reflect.DeepEqual(got.Charts, want) {
		t.Fatalf("got %+v want %+v", got.Charts, want)
	}
}

func TestHelmLock_KeyNormalisation(t *testing.T) {
	l := &HelmLock{}
	l.Set(HelmLockEntry{Repository: "https://Charts.Example.com/", Chart: "c", Version: "1", Digest: hexA})
	if _, ok := l.Lookup("https://charts.example.com", "c", "1"); !ok {
		t.Fatal("lookup failed")
	}
	l.Set(HelmLockEntry{Repository: "https://charts.example.com", Chart: "c", Version: "1", Digest: hexB})
	if len(l.Charts) != 1 || l.Charts[0].Digest != hexB {
		t.Fatalf("want one replaced entry, got %+v", l.Charts)
	}
}

func TestHelmLock_MissingFileIsEmpty(t *testing.T) {
	l, err := LoadHelmLock(t.TempDir())
	if err != nil || l == nil || len(l.Charts) != 0 {
		t.Fatalf("got %v %v", l, err)
	}
}

func TestHelmLock_RejectsBadDigest(t *testing.T) {
	for _, d := range []string{
		"sha256:" + strings.Repeat("A", 64),
		"sha256:abc",
		"sha512:" + strings.Repeat("a", 64),
	} {
		root := t.TempDir()
		writeLock(t, root, []byte("charts:\n  - repository: https://x.io\n    chart: c\n    version: \"1\"\n    digest: "+d+"\n"))
		if _, err := LoadHelmLock(root); err == nil {
			t.Errorf("digest %q accepted", d)
		}
	}
	root := t.TempDir()
	writeLock(t, root, []byte("charts: [unclosed"))
	if _, err := LoadHelmLock(root); err == nil {
		t.Error("bad yaml accepted")
	}
}

func TestHelmLock_CRLF(t *testing.T) {
	root := t.TempDir()
	writeLock(t, root, []byte("charts:\r\n  - repository: https://x.io\r\n    chart: c\r\n    version: \"1\"\r\n    digest: "+hexA+"\r\n"))
	l, err := LoadHelmLock(root)
	if err != nil || len(l.Charts) != 1 {
		t.Fatalf("got %v %v", l, err)
	}
}

func TestHelmLock_RenderIsDeterministic(t *testing.T) {
	l := &HelmLock{}
	l.Set(HelmLockEntry{Repository: "https://b.io", Chart: "x", Version: "1", Digest: hexA})
	l.Set(HelmLockEntry{Repository: "https://a.io", Chart: "x", Version: "1", Digest: hexB})
	a, err := l.Render()
	b, err2 := l.Render()
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	if string(a) != string(b) || strings.Contains(string(a), "\r") {
		t.Fatal("render not stable/LF")
	}
}

func TestHelmLockRepoOK(t *testing.T) {
	for in, want := range map[string]bool{
		"https://x.io": true, "https://x.io/charts/": true, "http://x.io": false,
		"oci://x.io": false, "https://u:p@x.io": false, "": false,
	} {
		if got := helmLockRepoOK(in); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
}

func TestHelmLockEligible(t *testing.T) {
	ok := HelmChartRef{Repository: "https://x.io", Chart: "c", Version: "1.0.0"}
	if !helmLockEligible(ok) {
		t.Fatal("base ref should be eligible")
	}
	for name, mut := range map[string]func(*HelmChartRef){
		"oci":        func(r *HelmChartRef) { r.IsOCI = true },
		"range":      func(r *HelmChartRef) { r.IsRange = true },
		"suppressed": func(r *HelmChartRef) { r.Suppressed = true },
		"insecure":   func(r *HelmChartRef) { r.Insecure = true },
		"noversion":  func(r *HelmChartRef) { r.Version = "" },
		"badrepo":    func(r *HelmChartRef) { r.Repository = "http://x.io" },
		"pinned":     func(r *HelmChartRef) { r.IsDigestPinned = true },
	} {
		r := ok
		mut(&r)
		if helmLockEligible(r) {
			t.Errorf("%s should be ineligible", name)
		}
	}
}
