package core

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// pushTags serves an in-memory registry holding host/team/app with the given
// tags, each built daysAgo days ago, and returns the host and each tag's digest.
func pushTags(t *testing.T, tags map[string]int) (string, map[string]string) {
	t.Helper()
	srv := httptest.NewServer(registry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")

	digests := map[string]string{}
	for tag, daysAgo := range tags {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		img, err = mutate.Time(img, time.Now().Add(-time.Duration(daysAgo)*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		ref, err := name.ParseReference(host + "/team/app:" + tag)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		digests[tag] = d.String()
	}
	return host, digests
}

func kubeManifest(image string) string {
	return "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: app\nspec:\n  template:\n    spec:\n      containers:\n        - name: app\n          image: " + image + "\n"
}

func runKube(t *testing.T, f *Flags, manifest string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "deploy.yaml")
	if err := os.WriteFile(file, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.UpdateKube(file); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestCommentTagFor(t *testing.T) {
	const img = "reg.example.com/team/app@sha256:abc"
	cases := map[string]string{
		img + " # 3.11-slim\n":           "3.11-slim",
		img + "   #   v1.2.3 trailing\n": "v1.2.3",
		img + " # pinned by security\n":  "",
		img + " # latest\n":              "",
		img + "\n":                       "",
		"other@sha256:abc # 1.0\n" + img: "",
	}
	for content, want := range cases {
		if got := commentTagFor(content, img); got != want {
			t.Errorf("%q: got %q, want %q", content, got, want)
		}
	}
}

func TestPinnedYAMLImageMovesWithItsComment(t *testing.T) {
	host, d := pushTags(t, map[string]int{"1.0": 60, "1.1": 10, "1.2": 1})
	pinned := host + "/team/app@" + d["1.0"] + " # 1.0"

	out := runKube(t, &Flags{}, kubeManifest(pinned))
	if !strings.Contains(out, host+"/team/app@"+d["1.2"]+" # 1.2") {
		t.Errorf("a newer release exists: digest and comment must both move to 1.2:\n%s", out)
	}
	if strings.Contains(out, "# 1.0") || strings.Contains(out, d["1.0"]) {
		t.Errorf("the old tag comment or digest was left behind:\n%s", out)
	}

	// A second run on the result must change nothing.
	if again := runKube(t, &Flags{}, out); again != out {
		t.Errorf("a second run changed the file:\n%s\n---\n%s", out, again)
	}
}

func TestPinnedYAMLImageHonoursStableAndPinOnly(t *testing.T) {
	host, d := pushTags(t, map[string]int{"1.0": 60, "1.1": 10, "1.2": 1})
	manifest := kubeManifest(host + "/team/app@" + d["1.0"] + " # 1.0")

	week := uint(7)
	if out := runKube(t, &Flags{Days: &week}, manifest); !strings.Contains(out, "@"+d["1.1"]+" # 1.1") {
		t.Errorf("--stable 7: 1.2 is a day old, so it must stop at 1.1:\n%s", out)
	}
	if out := runKube(t, &Flags{PinOnly: true}, manifest); out != manifest {
		t.Errorf("--pin-only must leave a pinned image exactly as it is:\n%s", out)
	}
}

func TestPinnedYAMLImageLeftAloneWhenNothingNewer(t *testing.T) {
	host, d := pushTags(t, map[string]int{"1.0": 60, "1.1": 10})
	manifest := kubeManifest(host + "/team/app@" + d["1.1"] + " # 1.1")

	out := runKube(t, &Flags{}, manifest)
	if !strings.Contains(out, host+"/team/app@"+d["1.1"]) || strings.Contains(out, "# 1.0") {
		t.Errorf("already on the newest release, the pin must stay:\n%s", out)
	}
	if strings.Count(out, "# 1.1") != 1 {
		t.Errorf("the comment must not be duplicated on a run that changes nothing:\n%s", out)
	}
}

func TestPinnedYAMLImageWithANoteNotATagIsNotMoved(t *testing.T) {
	host, d := pushTags(t, map[string]int{"1.0": 60, "1.1": 10, "1.2": 1})
	manifest := kubeManifest(host + "/team/app@" + d["1.0"] + " # pinned by security")

	out := runKube(t, &Flags{}, manifest)
	if strings.Contains(out, d["1.2"]) || strings.Contains(out, d["1.1"]) {
		t.Errorf("a comment that is not a version tag must never trigger an upgrade:\n%s", out)
	}
}
