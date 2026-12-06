package web

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const colorScheme = "\n      document.documentElement.dataset.theme = 'dark'\n    "

// build is a dashboard build as Vite makes it: index.html with an inline script and the entry module, and hashed assets.
var build = fstest.MapFS{
	"index.html": {Data: []byte(`<!doctype html>
<html lang="en">
  <head>
    <script>` + colorScheme + `</script>
    <script type="module" crossorigin src="/assets/index-Kmvvoj1b.js"></script>
  </head>
  <body><div id="root"></div></body>
</html>
`)},
	"favicon.svg":               {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
	"assets/index-Kmvvoj1b.js":  {Data: []byte("console.log('dashboard')\n")},
	"assets/index-BUl4wzM8.css": {Data: []byte("body{margin:0}\n")},
}

func get(t *testing.T, h http.Handler, method, path string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandler(t *testing.T) {
	h := Handler(build)
	index := string(build["index.html"].Data)

	for _, c := range []struct {
		name, path, body, contentType, cache string
		status                               int
	}{
		{"the dashboard's root", "/", index, "text/html; charset=utf-8", "no-cache", http.StatusOK},
		{"a route of the dashboard's, on reload", "/clusters/01a24c86-9f71-703b-a8d7-02651f045d8f", index, "text/html; charset=utf-8", "no-cache", http.StatusOK},
		{"index.html itself", "/index.html", index, "text/html; charset=utf-8", "no-cache", http.StatusOK},
		{"a hashed asset, cached for good", "/assets/index-Kmvvoj1b.js", "console.log('dashboard')\n", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable", http.StatusOK},
		{"a stylesheet", "/assets/index-BUl4wzM8.css", "body{margin:0}\n", "text/css; charset=utf-8", "public, max-age=31536000, immutable", http.StatusOK},
		{"a file outside assets, checked each time", "/favicon.svg", `<svg xmlns="http://www.w3.org/2000/svg"/>`, "image/svg+xml", "no-cache", http.StatusOK},
		// An older build's chunk isn't a page: index.html in its place would fail as a script
		{"a missing asset", "/assets/new-DAhpv3do.js", "404 page not found\n", "text/plain; charset=utf-8", "", http.StatusNotFound},
		{"a path that climbs out", "/assets/../../go.mod", "404 page not found\n", "text/plain; charset=utf-8", "", http.StatusNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := get(t, h, http.MethodGet, c.path, nil)
			if rec.Code != c.status || rec.Body.String() != c.body {
				t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != c.contentType {
				t.Errorf("Content-Type = %q, want %q", got, c.contentType)
			}
			if got := rec.Header().Get("Cache-Control"); got != c.cache {
				t.Errorf("Cache-Control = %q, want %q", got, c.cache)
			}
			if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("headers %v", rec.Header())
			}
		})
	}

	t.Run("the policy lets index.html's inline script run, and no other", func(t *testing.T) {
		sum := sha256.Sum256([]byte(colorScheme))
		want := "default-src 'self'; script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; object-src 'none'; " +
			"base-uri 'none'; form-action 'self'; frame-ancestors 'none'; require-trusted-types-for 'script'"
		if got := get(t, h, http.MethodGet, "/", nil).Header().Get("Content-Security-Policy"); got != want {
			t.Errorf("policy:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("an unchanged index.html isn't sent again", func(t *testing.T) {
		etag := get(t, h, http.MethodGet, "/", nil).Header().Get("ETag")
		if etag == "" {
			t.Fatal("no ETag")
		}
		rec := get(t, h, http.MethodGet, "/clusters", http.Header{"If-None-Match": {etag}})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("HEAD has no body", func(t *testing.T) {
		rec := get(t, h, http.MethodHead, "/", nil)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("status %d, body %q, headers %v", rec.Code, rec.Body.String(), rec.Header())
		}
	})

	t.Run("it only reads", func(t *testing.T) {
		rec := get(t, h, http.MethodPost, "/", nil)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("status %d, headers %v", rec.Code, rec.Header())
		}
	})
}

func TestHandlerWithoutABuild(t *testing.T) {
	files := fstest.MapFS{".gitkeep": {}}
	if Built(files) || !Built(build) {
		t.Fatal("Built is wrong")
	}
	rec := get(t, Handler(files), http.MethodGet, "/clusters", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "built without its dashboard") ||
		rec.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("status %d, body %q, headers %v", rec.Code, rec.Body.String(), rec.Header())
	}
}

// The binary embeds the directory the build is copied into, which always has at least its .gitkeep
func TestFiles(t *testing.T) {
	if _, err := Files().Open(".gitkeep"); err != nil {
		t.Fatal(err)
	}
}
