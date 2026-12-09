package auth

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// WhoamiResponse is the JSON returned by /api/cli/whoami. OrgID is the
// organisation the credential acts in; the gateway sends null when it has none.
type WhoamiResponse struct {
	Email     string   `json:"email"`
	GoogleSub string   `json:"googleSub"`
	OrgID     string   `json:"orgId"`
	Services  []string `json:"services"`
	IssuedAt  string   `json:"issuedAt"`
	Groups    []string `json:"groups,omitempty"`
	// IdentityID and IdentityStatus name the credential's identity in the
	// gateway's agent inventory.
	IdentityID     string `json:"identityId,omitempty"`
	IdentityStatus string `json:"identityStatus,omitempty"`
}

// Whoami calls /api/cli/whoami and returns the user info. If full is true,
// requests groups via ?groups=true. Dispatched through c.GetContext (bounded
// by ctx) so an expired/near-expiry OAuth session transparently refreshes
// (see internal/client's Do) instead of failing outright, without letting a
// stalled request hang past the caller's deadline.
func Whoami(ctx context.Context, c *client.Client, full bool) (*WhoamiResponse, error) {
	path := "/api/cli/whoami"
	if full {
		path += "?groups=true"
	}

	resp, err := c.GetContext(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, &client.NotSignedInError{}
	}

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("whoami failed (%d): %s", resp.StatusCode, textsafe.Clean(client.RefusalText(raw)))
	}

	var wr WhoamiResponse
	if err := client.DecodeJSON(resp.Body, &wr); err != nil {
		return nil, fmt.Errorf("decode whoami response: %w", err)
	}
	return &wr, nil
}
