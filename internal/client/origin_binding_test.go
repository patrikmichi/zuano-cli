package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/keychain"
)

func TestResolve_SessionIsNeverUsedAgainstAnotherGateway(t *testing.T) {
	withTempHome(t)
	t.Setenv("ZUANO_API_KEY", "")
	t.Setenv("ZUANO_EMAIL", "")
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	seedSession(t, "https://prod.example.com", "user@example.com", keychain.TokenData{AccessToken: "prod-access", RefreshToken: "prod-refresh"})

	if _, err := client.Resolve(other.URL); err != client.ErrNotLoggedIn {
		t.Fatalf("err = %v, want ErrNotLoggedIn", err)
	}
	if hits.Load() != 0 {
		t.Errorf("the other gateway received %d requests", hits.Load())
	}
}

func TestResolve_RefusesPlainHTTPToARemoteGateway(t *testing.T) {
	withTempHome(t)
	seedSession(t, "https://gw.example.com", "user@example.com", keychain.TokenData{AccessToken: "a", RefreshToken: "r"})
	for _, raw := range []string{"http://gw.example.com", "http://10.0.0.5", "ws://gw.example.com"} {
		if _, err := client.Resolve(raw); err == nil {
			t.Errorf("%s: expected a refusal", raw)
		}
	}
}

func TestResolve_RefreshTokenGoesOnlyToTheIssuingGateway(t *testing.T) {
	withTempHome(t)
	t.Setenv("ZUANO_API_KEY", "")
	t.Setenv("ZUANO_EMAIL", "")
	var bearer atomic.Value
	var refreshed atomic.Int32
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cli/refresh" {
			refreshed.Add(1)
		}
		if r.URL.Path != "/api/cli/refresh" {
			bearer.Store(r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer issuer.Close()
	var strayHits atomic.Int32
	stray := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { strayHits.Add(1) }))
	defer stray.Close()
	seedSession(t, issuer.URL, "user@example.com", keychain.TokenData{AccessToken: "access", RefreshToken: "refresh"})

	c, err := client.Resolve(issuer.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("/api/whoami")
	if err == nil {
		resp.Body.Close()
	}
	if refreshed.Load() == 0 {
		t.Error("the refresh went elsewhere than the issuing gateway")
	}
	if strayHits.Load() != 0 {
		t.Errorf("another gateway received %d requests", strayHits.Load())
	}
	if got, _ := bearer.Load().(string); !strings.HasPrefix(got, "Bearer ") {
		t.Errorf("authorization = %q", got)
	}
}

func TestResolve_SessionStoredBeforeGatewayBindingIsNotUsedInAnyNamespace(t *testing.T) {
	for _, service := range []string{"zuano-cli", "relay-cli"} {
		t.Run(service, func(t *testing.T) {
			withTempHome(t)
			t.Setenv("ZUANO_API_KEY", "")
			t.Setenv("ZUANO_EMAIL", "user@example.com")
			if err := keyring.Set(service, "oauth-refresh-token:user@example.com", `{"access_token":"old","refresh_token":"old"}`); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = keychain.DeleteUnboundToken("user@example.com") })
			if _, err := client.Resolve("https://legacy-check.example.com"); err != client.ErrNotLoggedIn {
				t.Fatalf("err = %v, want ErrNotLoggedIn", err)
			}
			if !keychain.HasUnboundToken("user@example.com") {
				t.Error("the stale entry is not reported")
			}
			if err := keychain.DeleteUnboundToken("user@example.com"); err != nil || keychain.HasUnboundToken("user@example.com") {
				t.Errorf("the stale entry survived its removal: %v", err)
			}
		})
	}
}

func TestDo_ABusyGatewayDuringRefreshIsNotReportedAsALoggedOutSession(t *testing.T) {
	withTempHome(t)
	t.Setenv("ZUANO_API_KEY", "")
	t.Setenv("ZUANO_EMAIL", "")
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cli/refresh" {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"refresh_in_progress","message":"Another refresh is running."}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer gw.Close()
	seedSession(t, gw.URL, "user@example.com", keychain.TokenData{AccessToken: "a", RefreshToken: "r"})
	c, err := client.Resolve(gw.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("/api/whoami")
	if resp != nil {
		resp.Body.Close()
	}
	var busy *client.RefreshUnavailableError
	if !errors.As(err, &busy) || busy.RetryAfter != "2" || !strings.Contains(err.Error(), "Another refresh is running.") {
		t.Fatalf("err = %v", err)
	}

	rejected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	}))
	defer rejected.Close()
	seedSession(t, rejected.URL, "user@example.com", keychain.TokenData{AccessToken: "a", RefreshToken: "r"})
	c, err = client.Resolve(rejected.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = c.Get("/api/whoami")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a refused refresh must stay a 401: %v", err)
	}
	resp.Body.Close()
}
