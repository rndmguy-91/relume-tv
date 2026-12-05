// Package repair owns the user-initiated Bridge Pro re-pairing transaction.
package repair

import (
	"context"
	"encoding/hex"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/relume-tv/internal/bridgepro"
	"github.com/trick77/relume-tv/internal/config"
)

var (
	ErrBusy      = errors.New("a bridge repair is already running")
	ErrHost      = errors.New("enter a private IPv4 address, without a port or URL")
	ErrNotPaired = errors.New("complete the initial setup before repairing the bridge")
	ErrJob       = errors.New("the repair has changed; reload its status")
)

// Status is deliberately free of credentials and certificate fingerprints.
type Status struct {
	ID                 string `json:"id,omitempty"`
	Phase              string `json:"phase"`
	Host               string `json:"host"`
	Message            string `json:"message"`
	Deadline           string `json:"deadline,omitempty"`
	CertificateChanged bool   `json:"certificateChanged"`
}

// Controller is the non-secret action surface exposed by the UI server.
type Controller interface {
	Status() Status
	Start(string) (Status, error)
	Cancel(string) (Status, error)
}

// Manager keeps a single cancellable job alive independently of browser requests.
// All network work targets the selected IP directly; mDNS is never required.
type Manager struct {
	mu          sync.Mutex
	ctx         context.Context
	cfg         *config.Config
	apply       func(*config.BridgePro)
	status      Status
	seq         uint64
	cancel      context.CancelFunc
	active      bool
	timeout     time.Duration
	interval    time.Duration
	fingerprint func(context.Context, string) (string, error)
	inspect     func(context.Context, *config.BridgePro) (bridgepro.ShortConfig, error)
	pair        func(context.Context, *config.BridgePro) (*bridgepro.PairResult, error)
	verify      func(context.Context, *config.BridgePro) (string, string, error)
}

// New constructs the production manager. apply must not call back into Config;
// it atomically installs the light provider alongside the persisted pairing.
func New(ctx context.Context, cfg *config.Config, apply func(*config.BridgePro)) *Manager {
	m := &Manager{
		ctx: ctx, cfg: cfg, apply: apply,
		timeout: 90 * time.Second, interval: 3 * time.Second,
		status:      Status{Phase: "idle"},
		fingerprint: bridgepro.FetchLeafFingerprintContext,
		inspect:     bridgepro.InspectContext,
	}
	m.pair = func(ctx context.Context, p *config.BridgePro) (*bridgepro.PairResult, error) {
		client := bridgepro.PinnedClient(p)
		defer client.CloseIdleConnections()
		return bridgepro.PairContext(ctx, client, p.Host, "relume-tv#repair")
	}
	m.verify = func(ctx context.Context, p *config.BridgePro) (string, string, error) {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		return bridgepro.New(p).BridgeInfoContext(ctx)
	}
	return m
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.status
	if s.Phase == "idle" {
		if p := m.cfg.GetPro(); p != nil {
			s.Host = p.Host
		}
	}
	return s
}

func (m *Manager) Start(host string) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active {
		return m.status, ErrBusy
	}
	old := m.cfg.GetPro()
	if old == nil || !m.cfg.Committed() {
		return m.status, ErrNotPaired
	}
	if err := m.ctx.Err(); err != nil {
		return m.status, err
	}
	host = strings.TrimSpace(host)
	if host == "" {
		host = old.Host
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is4() || !ip.IsPrivate() {
		return m.status, ErrHost
	}
	m.seq++
	ctx, cancel := context.WithTimeout(m.ctx, m.timeout)
	m.cancel, m.active = cancel, true
	deadline, _ := ctx.Deadline()
	m.status = Status{
		ID: strconv.FormatUint(m.seq, 10), Phase: "checking", Host: ip.String(),
		Message:  "Checking the bridge at this address…",
		Deadline: deadline.UTC().Format(time.RFC3339),
	}
	go m.run(ctx, cancel, old, ip.String())
	return m.status, nil
}

func (m *Manager) Cancel(id string) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id == "" || id != m.status.ID {
		return m.status, ErrJob
	}
	if m.active {
		m.cancel()
		m.status.Phase = "cancelling"
		m.status.Message = "Cancelling. Your previous pairing will be kept."
	}
	return m.status, nil
}

func (m *Manager) progress(ctx context.Context, phase, message string, changed bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	m.status.Phase, m.status.Message = phase, message
	m.status.CertificateChanged = changed
	return true
}

func (m *Manager) finish(ctx context.Context, phase, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		phase, message = "failed", "Pairing timed out. Your previous pairing was kept. Try again and briefly press the bridge link button when asked."
	case ctx.Err() != nil:
		phase, message = "cancelled", "Repair cancelled. Your previous pairing was kept."
	}
	m.status.Phase, m.status.Message = phase, message
	m.active, m.cancel = false, nil
}

func sameBridge(want, got string) bool {
	return want != "" && strings.EqualFold(want, got)
}

func (m *Manager) run(ctx context.Context, cancel context.CancelFunc, old *config.BridgePro, host string) {
	defer cancel()
	fp, err := m.fingerprint(ctx, host)
	decoded, decodeErr := hex.DecodeString(fp)
	if err != nil || decodeErr != nil || len(decoded) != 32 {
		m.finish(ctx, "failed", "Could not reach the bridge securely. Check its power, IP address and network connection. Your previous pairing was kept.")
		return
	}
	// This candidate is separate from the live config and always verifies its pin.
	// No old app/client key is sent to a device presenting a changed certificate.
	next := &config.BridgePro{Host: host, CertSHA256: fp}
	info, err := m.inspect(ctx, next)
	wantID := old.BridgeID
	if wantID == "" {
		wantID = old.DiscoveryID
	}
	idBytes, idErr := hex.DecodeString(info.BridgeID)
	if err != nil || info.ModelID != bridgepro.ModelHueBridgePro || idErr != nil || len(idBytes) != 8 {
		m.finish(ctx, "failed", "This address did not identify a Hue Bridge Pro. Check the bridge IP in the Hue app. Your previous pairing was kept.")
		return
	}
	if wantID != "" && !sameBridge(wantID, info.BridgeID) {
		m.finish(ctx, "failed", "This is a different bridge. Enter the address of the bridge already paired with relume-tv. Your previous pairing was kept.")
		return
	}
	next.BridgeID, next.DiscoveryID, next.Name = info.BridgeID, strings.ToLower(info.BridgeID), info.Name
	changed := !strings.EqualFold(old.CertSHA256, fp)
	if !m.progress(ctx, "waiting", "Briefly press the link button on your Hue Bridge Pro now. Do not hold it down.", changed) {
		m.finish(ctx, "cancelled", "")
		return
	}
	for {
		if ctx.Err() != nil {
			m.finish(ctx, "cancelled", "")
			return
		}
		result, pairErr := m.pair(ctx, next)
		if pairErr == nil {
			if result == nil || result.AppKey == "" {
				m.finish(ctx, "failed", "The bridge returned incomplete credentials. Your previous pairing was kept.")
				return
			}
			key, keyErr := hex.DecodeString(result.ClientKey)
			if keyErr != nil || len(key) != 16 {
				m.finish(ctx, "failed", "The bridge returned an invalid streaming key. Your previous pairing was kept.")
				return
			}
			next.AppKey, next.ClientKey = result.AppKey, result.ClientKey
			break
		}
		if !errors.Is(pairErr, bridgepro.ErrLinkButtonNotPressed) {
			m.finish(ctx, "failed", "The bridge rejected the pairing request or the connection was interrupted. Your previous pairing was kept.")
			return
		}
		timer := time.NewTimer(m.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	if !m.progress(ctx, "verifying", "Button detected. Verifying the new connection…", changed) {
		m.finish(ctx, "cancelled", "")
		return
	}
	name, id, err := m.verify(ctx, next)
	if err != nil || !sameBridge(next.BridgeID, id) {
		m.finish(ctx, "failed", "The new connection could not be verified against this bridge. Your previous pairing was kept.")
		return
	}
	if name != "" {
		next.Name = name
	}
	// Cancellation and commit are serialized: a successful Cancel never races a
	// later disk write. A watcher that changed the pairing makes this CAS fail.
	m.mu.Lock()
	if ctx.Err() != nil {
		m.mu.Unlock()
		m.finish(ctx, "cancelled", "")
		return
	}
	replaced, err := m.cfg.ReplacePro(old, next, func() {
		if m.apply != nil {
			m.apply(next)
		}
	})
	if err != nil || !replaced {
		m.status.Phase = "failed"
		m.status.Message = "The pairing changed in the meantime or could not be saved. The current pairing was kept. Check the connection before trying again."
	} else {
		m.status.Phase = "succeeded"
		m.status.Message = "Bridge connection restored. If the lights do not follow, toggle Ambilight off and back to Follow video on your TV."
	}
	m.active, m.cancel = false, nil
	m.mu.Unlock()
}
