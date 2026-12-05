package bridgepro

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/trick77/relume-tv/internal/config"
)

// ShortConfig identifies a bridge without sending any application credentials.
type ShortConfig struct {
	Name     string `json:"name"`
	BridgeID string `json:"bridgeid"`
	ModelID  string `json:"modelid"`
}

// PinnedClient refuses redirects so repair requests cannot leave the selected
// bridge. Every request after the initial fingerprint fetch verifies that pin.
func PinnedClient(p *config.BridgePro) *http.Client {
	c := HTTPClientFor(p)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// InspectContext checks the unauthenticated short config over the candidate pin.
func InspectContext(ctx context.Context, p *config.BridgePro) (ShortConfig, error) {
	var info ShortConfig
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+p.Host+"/api/0/config", nil)
	if err != nil {
		return info, err
	}
	c := PinnedClient(p)
	defer c.CloseIdleConnections()
	resp, err := c.Do(req)
	if err != nil {
		return info, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return info, fmt.Errorf("bridge identification: status %d", resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&info)
	return info, err
}
