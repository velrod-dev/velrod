// Package web serves the dashboard's production build, which the binary embeds, from the API's origin.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

// The build is copied in before the binary is built (nx build @velrod/server does it); .gitkeep keeps the directory
//
//go:embed all:dashboard
var embedded embed.FS

// Files returns the dashboard's build the binary embeds, which has no index.html when it was built without one.
func Files() fs.FS {
	files, err := fs.Sub(embedded, "dashboard")
	if err != nil {
		panic(err)
	}
	return files
}

// Built is whether files hold a dashboard build.
func Built(files fs.FS) bool {
	_, err := fs.Stat(files, "index.html")
	return err == nil
}

// Handler serves the dashboard from files: each file it has, and index.html for any other path that doesn't name a
// file, so the dashboard's router takes it. Without a build, every path gets a page saying so.
func Handler(files fs.FS) http.Handler {
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		return withHeaders(policy(notBuilt), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = io.WriteString(w, notBuilt)
		}))
	}
	h := &handler{files: files, etags: map[string]string{}}
	// Each file's ETag, so a browser checking whether index.html changed downloads it only when it has
	err = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		h.etags[name] = `"` + base64.RawURLEncoding.EncodeToString(sum[:16]) + `"`
		return nil
	})
	if err != nil {
		panic(err)
	}
	return withHeaders(policy(string(index)), h)
}

type handler struct {
	files fs.FS
	etags map[string]string
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if _, ok := h.etags[name]; !ok {
		// A missing file, like a chunk of an older build, is no page; any other path is one of the dashboard's
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		name = "index.html"
	}
	f, err := h.files.Open(name)
	if err != nil {
		http.Error(w, "Couldn't read the dashboard's files", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	content, ok := f.(io.ReadSeeker)
	if !ok {
		http.Error(w, "Couldn't read the dashboard's files", http.StatusInternalServerError)
		return
	}
	// Vite names each asset by its content, so one never changes; anything else is checked for a newer version
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("ETag", h.etags[name])
	http.ServeContent(w, r, name, time.Time{}, content)
}

// inlineScript is a script in index.html with no src, which the policy lets run by its hash
var inlineScript = regexp.MustCompile(`(?s)<script\b([^>]*)>(.*?)</script>`)

// policy is the Content-Security-Policy for the dashboard: its own files only, the inline scripts index.html has, no
// strings into DOM sinks that run code, and no framing.
func policy(index string) string {
	scripts := []string{"'self'"}
	for _, m := range inlineScript.FindAllStringSubmatch(index, -1) {
		if strings.Contains(m[1], "src=") {
			continue
		}
		sum := sha256.Sum256([]byte(m[2]))
		scripts = append(scripts, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
	}
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + strings.Join(scripts, " "),
		"object-src 'none'",
		"base-uri 'none'",
		"form-action 'self'",
		"frame-ancestors 'none'",
		"require-trusted-types-for 'script'",
	}, "; ")
}

// withHeaders adds the dashboard's security headers to every response from next.
func withHeaders(csp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// notBuilt is the page a binary built without the dashboard serves in its place.
const notBuilt = `<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Velrod</title>
<p>This velrod binary was built without its dashboard. In development, the dashboard runs on Vite: start it with pnpm dev and open http://localhost:5173. To build velrod with the dashboard in it, run pnpm nx build @velrod/server.</p>
`
