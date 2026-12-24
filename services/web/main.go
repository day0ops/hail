// Command web serves the rider single-page app embedded from dist/ and the
// runtime config the app loads before it starts, so one image works for any
// public URL.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/day0ops/hail/pkg/httpx"
)

// dist is the Vite build (make web). A committed .gitkeep keeps the embed
// valid when the bundle has not been built.
//
//go:embed all:dist
var dist embed.FS

const (
	// realmPath is the Keycloak realm path under the public URL.
	realmPath = "/auth/realms/hail"

	immutableCache = "public, max-age=31536000, immutable"
	revalidate     = "no-cache"
)

// backendPrefixes are routed to other services by the gateway; the SPA
// fallback must not answer for them.
var backendPrefixes = []string{"api", "auth", "tiles"}

// config is the runtime config served at /config.json.
type config struct {
	PublicURL string `json:"publicURL"`
	Authority string `json:"authority"`
	ClientID  string `json:"clientId"`
}

// configFromEnv reads PUBLIC_URL and OIDC_CLIENT_ID.
func configFromEnv() (config, error) {
	publicURL := strings.TrimRight(os.Getenv("PUBLIC_URL"), "/")
	clientID := os.Getenv("OIDC_CLIENT_ID")
	if publicURL == "" || clientID == "" {
		return config{}, errors.New("PUBLIC_URL and OIDC_CLIENT_ID are required")
	}
	return config{
		PublicURL: publicURL,
		Authority: publicURL + realmPath,
		ClientID:  clientID,
	}, nil
}

// securityHeaders is the fixed baseline every response carries: no MIME
// sniffing, no referrer beyond this origin, and no framing, so Confirm and
// Cancel can't be click-jacked.
var securityHeaders = map[string]string{
	"X-Content-Type-Options": "nosniff",
	"Referrer-Policy":        "same-origin",
	"X-Frame-Options":        "DENY",
}

// contentSecurityPolicy returns the Content-Security-Policy header value for
// the page in index: everything from this origin only, plus the hash of each
// inline script in index, so the policy cannot drift from the built page.
func contentSecurityPolicy(index []byte) string {
	scripts := "'self'"
	z := html.NewTokenizer(bytes.NewReader(index))
	for tt := z.Next(); tt != html.ErrorToken; tt = z.Next() {
		if tt != html.StartTagToken {
			continue
		}
		tag := z.Token()
		external := slices.ContainsFunc(tag.Attr, func(a html.Attribute) bool { return a.Key == "src" })
		if tag.DataAtom != atom.Script || external || z.Next() != html.TextToken {
			continue
		}
		// Text normalises newlines as a browser does before it hashes.
		sum := sha256.Sum256(z.Text())
		scripts += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return "default-src 'none'; script-src " + scripts + "; worker-src 'self'; style-src 'self'; " +
		"img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; manifest-src 'self'; " +
		"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}

// withSecurityHeaders sets securityHeaders, the content security policy for
// index and, when publicURL is https, HSTS on every response from next.
func withSecurityHeaders(next http.Handler, index []byte, publicURL string) http.Handler {
	headers := maps.Clone(securityHeaders)
	headers["Content-Security-Policy"] = contentSecurityPolicy(index)
	if strings.HasPrefix(publicURL, "https://") {
		headers["Strict-Transport-Security"] = "max-age=31536000"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		next.ServeHTTP(w, r)
	})
}

// newHandler serves files from fsys. Hashed files under /assets/ are cached
// forever. Any other path that is not a file and has no extension is a
// client-side route and gets index.html; a missing asset is a 404. Every
// response carries the security headers of withSecurityHeaders.
func newHandler(fsys fs.FS, cfg config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, http.StatusOK, cfg)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if info, err := fs.Stat(fsys, name); name != "" && err == nil && info.Mode().IsRegular() {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", immutableCache)
			} else {
				w.Header().Set("Cache-Control", revalidate)
			}
			http.ServeFileFS(w, r, fsys, name)
			return
		}

		// Backend prefixes the gateway owns: a miss is an API error, not a page.
		for _, prefix := range backendPrefixes {
			if name == prefix || strings.HasPrefix(name, prefix+"/") {
				httpx.WriteError(w, http.StatusNotFound, "not_found", "no such endpoint")
				return
			}
		}

		if strings.HasPrefix(name, "assets/") || path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", revalidate)
		http.ServeFileFS(w, r, fsys, "index.html")
	})
	// Without an index.html there is no inline script to allow.
	index, _ := fs.ReadFile(fsys, "index.html")
	return withSecurityHeaders(mux, index, cfg.PublicURL)
}

func main() {
	cfg, err := configFromEnv()
	if err != nil {
		log.Fatalf("web: %v", err)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	fsys, err := fs.Sub(dist, "dist")
	if err != nil {
		log.Fatalf("web: embedded dist: %v", err)
	}
	if _, err := fs.Stat(fsys, "index.html"); err != nil {
		log.Fatal("web: embedded dist has no index.html; run `make web` before building")
	}

	srv := httpx.NewServer(":"+port, newHandler(fsys, cfg), func() bool { return true })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("web: metrics serve: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	go func() {
		log.Printf("web: listening on :%s", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("web: serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("web: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("web: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("web: metrics shutdown: %v", err)
	}
}
