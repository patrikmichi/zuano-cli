package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"testing"

	"github.com/patrikmichi/zuano-cli/internal/keychain"
)

var loopbackCallback = regexp.MustCompile(`^http://127\.0\.0\.1:\d+/callback$`)

// strictGateway answers the CLI login routes the way the gateway does: the
// authorize route accepts one client id and a loopback callback with S256, and
// a strict organisation refuses the code exchange unless it carries a DPoP
// proof.
func strictGateway(t *testing.T, proofSeen *bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cli/authorize":
			q := r.URL.Query()
			if q.Get("client_id") != "zuano-cli" || !loopbackCallback.MatchString(q.Get("redirect_uri")) || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
				http.Error(w, "invalid_client", http.StatusBadRequest)
				return
			}
			cb, _ := url.Parse(q.Get("redirect_uri"))
			cq := cb.Query()
			cq.Set("code", "code-1")
			cq.Set("state", q.Get("state"))
			cb.RawQuery = cq.Encode()
			http.Redirect(w, r, cb.String(), http.StatusFound)
		case "/api/cli/token":
			if r.Header.Get("DPoP") == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_dpop_proof"}`))
				return
			}
			*proofSeen = true
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "a", "refresh_token": "r", "token_type": "DPoP", "email": "user@example.com", "expires_in": 600})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLogin_IsAcceptedByTheGatewayAuthorizeRouteAndBindsAStrictSession(t *testing.T) {
	withTempHome(t)
	var proofSeen bool
	srv := strictGateway(t, &proofSeen)

	original := openBrowser
	t.Cleanup(func() { openBrowser = original })
	openBrowser = func(authorizeURL string) error {
		go func() {
			noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := noFollow.Get(authorizeURL)
			if err != nil {
				return
			}
			resp.Body.Close()
			if loc := resp.Header.Get("Location"); loc != "" {
				if cb, err := http.Get(loc); err == nil {
					cb.Body.Close()
				}
			}
		}()
		return nil
	}

	res, err := Login(context.Background(), srv.URL, keychain.ProfileHuman)
	if err != nil {
		t.Fatalf("the gateway refused the login: %v", err)
	}
	if !proofSeen {
		t.Error("the code exchange carried no DPoP proof")
	}
	tok, err := keychain.ReadToken(srv.URL, res.Email)
	if err != nil || tok.DPoPKey == "" {
		t.Errorf("the session is not bound to a device key: %+v, %v", tok, err)
	}
}
