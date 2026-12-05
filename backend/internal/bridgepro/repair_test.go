package bridgepro

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trick77/relume-tv/internal/config"
)

func TestRepairPairsOnlyOnLinkButtonResponse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(appKeyHeader) != "" {
			t.Error("old app key sent to pairing endpoint")
		}
		_, _ = w.Write([]byte(`[{"error":{"type":101,"description":"link button not pressed"}}]`))
	}))
	defer srv.Close()
	candidate := &config.BridgePro{Host: proHost(t, srv), CertSHA256: pinOf(t, srv)}
	client := PinnedClient(candidate)
	defer client.CloseIdleConnections()
	if _, err := PairContext(t.Context(), client, candidate.Host, "repair"); !errors.Is(err, ErrLinkButtonNotPressed) {
		t.Fatalf("error=%v", err)
	}
}

func TestRepairInspectionChecksPinAndNeverFollowsRedirects(t *testing.T) {
	var targetCalled bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetCalled = true }))
	defer target.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	candidate := &config.BridgePro{Host: proHost(t, srv), CertSHA256: pinOf(t, srv)}
	if _, err := InspectContext(t.Context(), candidate); err == nil || targetCalled {
		t.Fatal("inspection followed a redirect")
	}
	candidate.CertSHA256 = strings.Repeat("0", 64)
	if _, err := InspectContext(t.Context(), candidate); err == nil {
		t.Fatal("inspection accepted wrong certificate")
	}
}

func TestRepairPairingHonorsCancellation(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("cancelled request reached bridge") }))
	defer srv.Close()
	p := &config.BridgePro{Host: proHost(t, srv), CertSHA256: pinOf(t, srv)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := PinnedClient(p)
	defer c.CloseIdleConnections()
	if _, err := PairContext(ctx, c, p.Host, "repair"); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
}
