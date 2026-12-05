package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocalAccessRoutesOnlyBrowserPathsOnConfiguredName(t *testing.T) {
	clip := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	ui := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
	h := LocalAccess(clip, ui, "relume-tv.local")
	for _, tt := range []struct {
		host, path string
		want       int
	}{
		{"relume-tv.local", "/", 202},
		{"RELUME-TV.LOCAL:80", "/app.js", 202},
		{"relume-tv.local.", "/repair.js", 202},
		{"relume-tv.local", "/api/events", 202},
		{"relume-tv.local", "/api/bridge/repair", 202},
		{"192.0.2.10", "/", 418},
		{"2c4d54ea2832.local", "/api/state", 418},
		{"evil.example", "/", 418},
		{"relume-tv.local.evil.example", "/api/bridge/repair", 418},
		{"relume-tv.local", "/description.xml", 418},
		{"relume-tv.local", "/api/config", 418},
		{"relume-tv.local", "/api/tv-token/lights", 418},
		{"relume-tv.local", "/api", 418},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://"+tt.host+tt.path, nil))
		if rec.Code != tt.want {
			t.Errorf("%s%s: %d want %d", tt.host, tt.path, rec.Code, tt.want)
		}
	}
	for _, disabled := range []http.Handler{LocalAccess(clip, nil, "relume-tv.local"), LocalAccess(clip, ui, "")} {
		rec := httptest.NewRecorder()
		disabled.ServeHTTP(rec, httptest.NewRequest("GET", "http://relume-tv.local/", nil))
		if rec.Code != 418 {
			t.Fatal("UI exposed when disabled")
		}
	}
}

func TestRepairAcceptsOnlyConfiguredLocalNameAndSameOrigin(t *testing.T) {
	for _, tt := range []struct {
		host, origin string
		want         int
	}{
		{"relume-tv.local", "http://relume-tv.local", 202},
		{"relume-tv.local:33100", "http://relume-tv.local:33100", 202},
		{"RELUME-TV.LOCAL.", "http://RELUME-TV.LOCAL.", 202},
		{"relume-tv.local:33100", "http://relume-tv.local", 403},
		{"relume-tv.local", "http://evil.local", 403},
		{"other.local", "http://other.local", 403},
		{"relume-tv.local.evil.example", "http://relume-tv.local.evil.example", 403},
	} {
		s := NewServer(":33100", NewHub(1), fakeSource{}, discardLog())
		f := &fakeRepair{}
		s.SetRepairController(f)
		s.SetLocalHostname("relume-tv.local")
		req := httptest.NewRequest("POST", "http://"+tt.host+"/api/bridge/repair", strings.NewReader(`{"host":"192.168.1.135"}`))
		req.Header.Set("Origin", tt.origin)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("host=%s origin=%s: %d want %d", tt.host, tt.origin, rec.Code, tt.want)
		}
		if tt.want == 403 && f.starts != 0 {
			t.Fatal("untrusted origin started repair")
		}
	}
}

func TestLocalAccessServesRealUIAndRepairOnPort80(t *testing.T) {
	s := NewServer(":33100", NewHub(1), fakeSource{}, discardLog())
	s.SetLocalHostname("relume-tv.local")
	f := &fakeRepair{}
	s.SetRepairController(f)
	clip := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := LocalAccess(clip, s.Handler(), "relume-tv.local")
	for _, tt := range []struct{ path, marker string }{
		{"/", "repair.js"}, {"/repair.js", "Restore your connection"}, {"/api/state", `"version"`},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://relume-tv.local"+tt.path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), tt.marker) {
			t.Fatalf("%s: status=%d body=%s", tt.path, rec.Code, rec.Body.String())
		}
	}
	req := httptest.NewRequest("POST", "http://relume-tv.local/api/bridge/repair", strings.NewReader(`{"host":"192.168.1.135"}`))
	req.Header.Set("Origin", "http://relume-tv.local")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 202 || f.starts != 1 {
		t.Fatalf("repair through port 80: status=%d starts=%d", rec.Code, f.starts)
	}
}
