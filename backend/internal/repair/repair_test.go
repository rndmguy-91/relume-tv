package repair

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/relume-tv/internal/bridgepro"
	"github.com/trick77/relume-tv/internal/config"
)

const testBridgeID = "001788FFFE112233"

func repairFixture(t *testing.T) (*Manager, *config.Config, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetPro(&config.BridgePro{
		Host: "192.168.1.135", BridgeID: testBridgeID, DiscoveryID: strings.ToLower(testBridgeID),
		AppKey: "old-app", ClientKey: strings.Repeat("01", 16), CertSHA256: strings.Repeat("a", 64),
	}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.AddAPIUser(&config.APIUser{Username: "tv-token", DeviceType: "Ambilight#65OLED856/12"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Commit(); err != nil {
		t.Fatal(err)
	}
	m := New(t.Context(), cfg, nil)
	m.interval = time.Millisecond
	m.fingerprint = func(context.Context, string) (string, error) { return strings.Repeat("b", 64), nil }
	m.inspect = func(_ context.Context, p *config.BridgePro) (bridgepro.ShortConfig, error) {
		if p.AppKey != "" || p.ClientKey != "" || p.SkipTLSVerify || p.CertSHA256 == "" {
			t.Error("candidate leaked credentials or disabled pinning")
		}
		return bridgepro.ShortConfig{BridgeID: testBridgeID, ModelID: "BSB003", Name: "My bridge"}, nil
	}
	m.pair = func(context.Context, *config.BridgePro) (*bridgepro.PairResult, error) {
		return &bridgepro.PairResult{AppKey: "new-app", ClientKey: strings.Repeat("02", 16)}, nil
	}
	m.verify = func(context.Context, *config.BridgePro) (string, string, error) {
		return "My bridge", testBridgeID, nil
	}
	return m, cfg, path
}

func awaitFinished(t *testing.T, m *Manager) Status {
	t.Helper()
	deadline := time.After(2 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		s := m.Status()
		if s.ID != "" && (s.Phase == "succeeded" || s.Phase == "failed" || s.Phase == "cancelled") {
			return s
		}
		select {
		case <-deadline:
			t.Fatal("repair did not finish")
			return Status{}
		case <-tick.C:
		}
	}
}

func TestRepairPersistsOnlyValidatedPairingAndPreservesTV(t *testing.T) {
	m, cfg, path := repairFixture(t)
	serial := cfg.Identity.Serial
	var applied atomic.Int32
	m.apply = func(p *config.BridgePro) {
		if p.AppKey != "new-app" {
			t.Error("provider received old credentials")
		}
		applied.Add(1)
	}
	var attempts atomic.Int32
	m.pair = func(_ context.Context, p *config.BridgePro) (*bridgepro.PairResult, error) {
		if p.Host != "192.168.1.136" || p.AppKey != "" {
			t.Error("wrong candidate target or credentials")
		}
		if attempts.Add(1) == 1 {
			return nil, bridgepro.ErrLinkButtonNotPressed
		}
		return &bridgepro.PairResult{AppKey: "new-app", ClientKey: strings.Repeat("02", 16)}, nil
	}
	if _, err := m.Start("192.168.1.136"); err != nil {
		t.Fatal(err)
	}
	s := awaitFinished(t, m)
	if s.Phase != "succeeded" || !s.CertificateChanged || applied.Load() != 1 {
		t.Fatalf("status=%+v applied=%d", s, applied.Load())
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p := reloaded.GetPro()
	if p.Host != "192.168.1.136" || p.AppKey != "new-app" || p.CertSHA256 != strings.Repeat("b", 64) || p.SkipTLSVerify {
		t.Fatalf("wrong persisted pairing: host=%s", p.Host)
	}
	if !reloaded.HasAPIUser("tv-token") || reloaded.Identity.Serial != serial {
		t.Fatal("repair replaced TV identity or tokens")
	}
}

func TestRepairFailuresKeepOldPairing(t *testing.T) {
	for _, kind := range []string{"unreachable", "wrong-model", "wrong-bridge", "pair-error", "bad-key", "verify-error", "verify-id"} {
		t.Run(kind, func(t *testing.T) {
			m, cfg, path := repairFixture(t)
			old := cfg.GetPro()
			switch kind {
			case "unreachable":
				m.fingerprint = func(context.Context, string) (string, error) { return "", errors.New("offline") }
			case "wrong-model":
				m.inspect = func(context.Context, *config.BridgePro) (bridgepro.ShortConfig, error) {
					return bridgepro.ShortConfig{ModelID: "BSB002", BridgeID: testBridgeID}, nil
				}
			case "wrong-bridge":
				m.inspect = func(context.Context, *config.BridgePro) (bridgepro.ShortConfig, error) {
					return bridgepro.ShortConfig{ModelID: "BSB003", BridgeID: "001788FFFE000001"}, nil
				}
			case "pair-error":
				m.pair = func(context.Context, *config.BridgePro) (*bridgepro.PairResult, error) {
					return nil, errors.New("not a retryable link-button response")
				}
			case "bad-key":
				m.pair = func(context.Context, *config.BridgePro) (*bridgepro.PairResult, error) {
					return &bridgepro.PairResult{AppKey: "new", ClientKey: "bad"}, nil
				}
			case "verify-error":
				m.verify = func(context.Context, *config.BridgePro) (string, string, error) {
					return "", "", errors.New("unauthorized")
				}
			case "verify-id":
				m.verify = func(context.Context, *config.BridgePro) (string, string, error) { return "", "001788FFFE000001", nil }
			}
			if _, err := m.Start(""); err != nil {
				t.Fatal(err)
			}
			if s := awaitFinished(t, m); s.Phase != "failed" {
				t.Fatalf("status=%+v", s)
			}
			if cfg.GetPro() != old {
				t.Fatal("failed repair changed live pairing")
			}
			reloaded, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if reloaded.GetPro().AppKey != "old-app" {
				t.Fatal("failed repair changed saved pairing")
			}
		})
	}
}

func TestRepairCancelAndTimeoutKeepOldPairing(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "timeout"}[timeout], func(t *testing.T) {
			m, cfg, _ := repairFixture(t)
			old := cfg.GetPro()
			entered := make(chan struct{})
			m.timeout = time.Second
			if timeout {
				m.timeout = 100 * time.Millisecond
			}
			m.pair = func(ctx context.Context, _ *config.BridgePro) (*bridgepro.PairResult, error) {
				close(entered)
				<-ctx.Done()
				// Even a late success after cancellation must never be committed.
				return &bridgepro.PairResult{AppKey: "late", ClientKey: strings.Repeat("02", 16)}, nil
			}
			s, err := m.Start("")
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("pairing not started")
			}
			if !timeout {
				if _, err := m.Start(""); !errors.Is(err, ErrBusy) {
					t.Fatalf("second start: %v", err)
				}
				if _, err := m.Cancel("another-job"); !errors.Is(err, ErrJob) {
					t.Fatalf("stale cancel: %v", err)
				}
				if _, err := m.Cancel(s.ID); err != nil {
					t.Fatal(err)
				}
			}
			want := "cancelled"
			if timeout {
				want = "failed"
			}
			if s := awaitFinished(t, m); s.Phase != want {
				t.Fatalf("status=%+v", s)
			}
			if cfg.GetPro() != old {
				t.Fatal("cancelled or timed-out repair committed")
			}
		})
	}
}

func TestRepairDoesNotOverwriteConcurrentReconnect(t *testing.T) {
	m, cfg, _ := repairFixture(t)
	updated := *cfg.GetPro()
	updated.Host = "192.168.1.140"
	m.verify = func(context.Context, *config.BridgePro) (string, string, error) {
		if err := cfg.SetPro(&updated); err != nil {
			t.Error(err)
		}
		return "", testBridgeID, nil
	}
	if _, err := m.Start(""); err != nil {
		t.Fatal(err)
	}
	if s := awaitFinished(t, m); s.Phase != "failed" {
		t.Fatalf("status=%+v", s)
	}
	if cfg.GetPro() != &updated {
		t.Fatal("repair overwrote concurrent reconnect")
	}
}

func TestRepairRejectsNonLANAddressesBeforeNetworkIO(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "8.8.8.8", "bridge.local", "https://192.168.1.135", "192.168.1.135:443", "::1", "::ffff:192.168.1.135"} {
		m, _, _ := repairFixture(t)
		if _, err := m.Start(host); !errors.Is(err, ErrHost) {
			t.Errorf("%q: %v", host, err)
		}
	}
}
