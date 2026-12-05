package webui

import (
	"net/http"
	"net/url"
	"strings"
)

// LocalAccess serves the UI on the existing TV HTTP port only for the configured
// browser name and the UI's exact routes. Hue discovery/control paths and IP-based
// TV requests keep going to clip. A nil UI or empty name adds no routes.
func LocalAccess(clip, ui http.Handler, localHostname string) http.Handler {
	if ui == nil || localHostname == "" {
		return clip
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := (&url.URL{Host: r.Host}).Hostname()
		if matchesLocalHostname(host, localHostname) && isUIPath(r.URL.Path) {
			ui.ServeHTTP(w, r)
			return
		}
		clip.ServeHTTP(w, r)
	})
}

func matchesLocalHostname(host, configured string) bool {
	return configured != "" && strings.EqualFold(strings.TrimSuffix(host, "."), configured)
}

func isUIPath(path string) bool {
	switch path {
	case "/", "/index.html", "/app.js", "/app.css", "/repair.js",
		"/api/state", "/api/events", "/api/bridge/repair", "/api/bridge/repair/cancel":
		return true
	}
	return false
}
