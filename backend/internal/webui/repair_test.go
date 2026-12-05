package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trick77/relume-tv/internal/repair"
)

type fakeRepair struct {
	starts, cancels int
	host, id        string
}

func (f *fakeRepair) Status() repair.Status {
	return repair.Status{ID: "7", Phase: "waiting", Host: "192.168.1.135"}
}
func (f *fakeRepair) Start(host string) (repair.Status, error) {
	f.starts++
	f.host = host
	return f.Status(), nil
}
func (f *fakeRepair) Cancel(id string) (repair.Status, error) {
	f.cancels++
	f.id = id
	return repair.Status{ID: id, Phase: "cancelled"}, nil
}

func TestRepairHTTPActionsAndStatus(t *testing.T) {
	s := NewServer(":0", NewHub(1), fakeSource{}, discardLog())
	f := &fakeRepair{}
	s.SetRepairController(f)
	for _, tt := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/api/bridge/repair", "", 200},
		{"POST", "/api/bridge/repair", `{"host":"192.168.1.135"}`, 202},
		{"POST", "/api/bridge/repair/cancel", `{"id":"7"}`, 200},
	} {
		req := httptest.NewRequest(tt.method, "http://192.168.2.170:33100"+tt.path, strings.NewReader(tt.body))
		req.Header.Set("Origin", "http://192.168.2.170:33100")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != tt.code {
			t.Errorf("%s: %d %s", tt.path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Error("repair response cached")
		}
		for _, key := range []string{"appKey", "clientKey", "certSha256"} {
			if strings.Contains(rec.Body.String(), key) {
				t.Errorf("response leaked %s", key)
			}
		}
	}
	if f.starts != 1 || f.cancels != 1 || f.host != "192.168.1.135" || f.id != "7" {
		t.Fatalf("actions=%+v", f)
	}
}

func TestRepairHTTPRejectsCrossOriginAndMalformedRequests(t *testing.T) {
	for _, tt := range []struct {
		name, host, origin, contentType, body string
		code                                  int
	}{
		{"missing-origin", "192.168.2.170:33100", "", "application/json", `{}`, 403},
		{"null-origin", "192.168.2.170:33100", "null", "application/json", `{}`, 403},
		{"cross-origin", "192.168.2.170:33100", "https://evil.example", "application/json", `{}`, 403},
		{"rebinding", "evil.example", "http://evil.example", "application/json", `{}`, 403},
		{"form", "192.168.2.170:33100", "http://192.168.2.170:33100", "application/x-www-form-urlencoded", `host=x`, 415},
		{"unknown-field", "192.168.2.170:33100", "http://192.168.2.170:33100", "application/json", `{"skipTlsVerify":true}`, 400},
		{"trailing-json", "192.168.2.170:33100", "http://192.168.2.170:33100", "application/json", `{} {}`, 400},
		{"too-large", "192.168.2.170:33100", "http://192.168.2.170:33100", "application/json", `{"host":"` + strings.Repeat("x", 2048) + `"}`, 400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := NewServer(":0", NewHub(1), fakeSource{}, discardLog())
			f := &fakeRepair{}
			s.SetRepairController(f)
			req := httptest.NewRequest("POST", "http://"+tt.host+"/api/bridge/repair", strings.NewReader(tt.body))
			req.Header.Set("Origin", tt.origin)
			req.Header.Set("Content-Type", tt.contentType)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != tt.code || f.starts != 0 {
				t.Fatalf("status=%d starts=%d", rec.Code, f.starts)
			}
		})
	}
}

func TestRepairHTTPUnavailableWhenNotWired(t *testing.T) {
	s := NewServer(":0", NewHub(1), fakeSource{}, discardLog())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/bridge/repair", nil))
	if rec.Code != 503 {
		t.Fatalf("status=%d", rec.Code)
	}
}
