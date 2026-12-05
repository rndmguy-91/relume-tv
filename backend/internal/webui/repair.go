package webui

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strings"

	"github.com/trick77/relume-tv/internal/repair"
	"github.com/trick77/ship/kit/httpx"
)

func (s *Server) handleRepairStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.repair == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "bridge repair is unavailable")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, s.repair.Status())
}

// Repair changes credentials. Require same-origin JSON from a local IP,
// localhost or the explicitly configured mDNS name, rejecting other DNS hosts.
// This does not add authentication; the UI still assumes a trusted LAN.
func (s *Server) repairRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	w.Header().Set("Cache-Control", "no-store")
	origin, err := url.Parse(r.Header.Get("Origin"))
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	validHost := false
	if origin != nil {
		ip, ipErr := netip.ParseAddr(origin.Hostname())
		validHost = origin.Hostname() == "localhost" || (ipErr == nil && (ip.IsPrivate() || ip.IsLoopback())) ||
			matchesLocalHostname(origin.Hostname(), s.localHostname)
	}
	if err != nil || origin == nil || !validHost || origin.Scheme != scheme || !strings.EqualFold(origin.Host, r.Host) || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		httpx.WriteError(w, http.StatusForbidden, "open the relume-tv UI using its configured local name or local IP address")
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		httpx.WriteError(w, http.StatusForbidden, "same-origin request required")
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		httpx.WriteError(w, http.StatusUnsupportedMediaType, "application/json required")
		return false
	}
	if s.repair == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "bridge repair is unavailable")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid repair request")
		return false
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		httpx.WriteError(w, http.StatusBadRequest, "expected one JSON object")
		return false
	}
	return true
}

func (s *Server) handleRepairStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Host string `json:"host"`
	}
	if !s.repairRequest(w, r, &body) {
		return
	}
	status, err := s.repair.Start(body.Host)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, repair.ErrBusy) || errors.Is(err, repair.ErrNotPaired) {
			code = http.StatusConflict
		}
		httpx.WriteError(w, code, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, status)
}

func (s *Server) handleRepairCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !s.repairRequest(w, r, &body) {
		return
	}
	status, err := s.repair.Cancel(body.ID)
	if err != nil {
		httpx.WriteError(w, http.StatusConflict, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}
