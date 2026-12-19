package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const idxHex = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const idxYAML = `apiVersion: v1
entries:
  nginx:
    - version: 1.2.0
      digest: ` + idxHex + `
      created: "2024-05-01T10:00:00Z"
    - version: 1.1.0
      digest: sha256:` + idxHex + `
      created: "2024-04-01T10:00:00Z"
    - version: 1.0.0
      created: "2024-03-01T10:00:00Z"
`

func useTLS(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	old := helmHTTPClient
	helmHTTPClient = func() *http.Client { return newHelmClient(srv.Client().Transport) }
	t.Cleanup(func() { helmHTTPClient = old; srv.Close() })
	return srv
}

func TestHelmIndex_Find(t *testing.T) {
	srv := useTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.yaml" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(idxYAML))
	}))
	idx, err := helmIndexFetch(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d, created, ok := idx.Find("nginx", "1.2.0")
	if !ok || d != "sha256:"+idxHex || !created.Equal(time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %q %v %v", d, created, ok)
	}
	if d, _, ok := idx.Find("nginx", "1.1.0"); !ok || d != "sha256:"+idxHex {
		t.Fatalf("prefixed digest: %q %v", d, ok)
	}
	for _, v := range []string{"v1.2.0", "9.9.9", ""} {
		if _, _, ok := idx.Find("nginx", v); ok {
			t.Errorf("version %q found", v)
		}
	}
	if _, _, ok := idx.Find("other", "1.2.0"); ok {
		t.Error("unknown chart found")
	}
}

func TestHelmIndex_NoDigestNotOK(t *testing.T) {
	srv := useTLS(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(idxYAML))
	}))
	idx, err := helmIndexFetch(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := idx.Find("nginx", "1.0.0"); ok {
		t.Fatal("entry without digest should not be ok")
	}
}

func TestHelmIndexFetch_SizeCap(t *testing.T) {
	srv := useTLS(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := []byte(strings.Repeat("#", 1<<20))
		for i := 0; i < 65; i++ {
			_, _ = w.Write(chunk)
		}
	}))
	if _, err := helmIndexFetch(srv.URL); err == nil {
		t.Fatal("expected size cap error")
	}
}

func TestHelmIndexFetch_RefusesHTTPRedirect(t *testing.T) {
	srv := useTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/index.yaml", http.StatusFound)
	}))
	if _, err := helmIndexFetch(srv.URL); err == nil {
		t.Fatal("expected redirect refusal")
	}
}

func TestHelmIndexFetch_Non200Errors(t *testing.T) {
	srv := useTLS(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	if _, err := helmIndexFetch(srv.URL); err == nil {
		t.Fatal("expected error")
	}
}

func TestHelmIndexFetch_RefusesUserinfo(t *testing.T) {
	called := false
	srv := useTLS(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	u := strings.Replace(srv.URL, "https://", "https://u:p@", 1)
	_, err := helmIndexFetch(u)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "u:p") || strings.Contains(err.Error(), ":p@") {
		t.Fatalf("error leaks credentials: %v", err)
	}
	if called {
		t.Fatal("request was made")
	}
}
