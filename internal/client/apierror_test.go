package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func refusalServer(t *testing.T, status int, headers map[string]string, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, "tok")
}

func TestEntitlementRefusalsMapToTheDocumentedExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   int
	}{
		{"plan required", 402, `{"error":"plan_required","message":"run_code needs the Pro plan","feature":"sandbox.run_code","current_plan":"free","required_plan":"pro","upgrade_url":"https://gw.example/settings/billing/plans?highlight=sandbox.run_code"}`, ExitPlanRequired},
		{"limit reached", 402, `{"error":"limit_reached","message":"seat limit","limit":"seats","current":3,"max":3,"upgrade_url":"https://gw.example/u"}`, ExitPlanRequired},
		{"verification", 402, `{"error":"verification_required","message":"verify the organisation"}`, ExitPlanRequired},
		{"quota", 402, `{"error":"quota_exceeded","message":"tool calls used up","meter":"tool_calls","resets_at":"2026-11-01T00:00:00Z"}`, ExitUsageExhausted},
		{"spend cap", 402, `{"error":"spend_cap_reached","message":"cap reached"}`, ExitUsageExhausted},
		{"billing unavailable", 503, `{"error":"billing_unavailable","message":"try again"}`, ExitBillingDown},
		{"org suspended", 403, `{"error":"org_suspended","message":"suspended"}`, ExitSuspended},
		{"seat suspended", 403, `{"error":"seat_suspended","message":"no seat"}`, ExitSuspended},
		{"identity suspended", 403, `{"error":"identity_suspended","message":"this agent is suspended"}`, ExitSuspended},
		{"identity revoked", 403, `{"error":"identity_revoked","message":"this agent was revoked"}`, ExitSuspended},
		{"identity expired", 403, `{"error":"identity_expired","message":"this agent expired"}`, ExitSuspended},
		{"identity refused", 403, `{"error":"identity_refused","message":"the identity this run started under cannot run it"}`, ExitSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := refusalServer(t, tc.status, map[string]string{"Retry-After": "30"}, tc.body)
			resp, err := c.Get("/x")
			var ent *EntitlementError
			if !errors.As(err, &ent) || resp != nil {
				t.Fatalf("resp = %v, err = %v, want an *EntitlementError", resp, err)
			}
			if ent.ExitCode() != tc.code {
				t.Errorf("exit code = %d, want %d", ent.ExitCode(), tc.code)
			}
			if ent.Status != tc.status {
				t.Errorf("status = %d", ent.Status)
			}
		})
	}
}

func TestEntitlementErrorMessageNamesThePlanAndTheUpgradeLink(t *testing.T) {
	c := refusalServer(t, 402, nil, `{"error":"plan_required","message":"run_code needs the Pro plan","feature":"sandbox.run_code","current_plan":"free","required_plan":"pro","upgrade_url":"https://gw.example/settings/billing/plans?highlight=sandbox.run_code"}`)
	_, err := c.Get("/x")
	for _, want := range []string{"run_code needs the Pro plan", "plan free", "needs pro", "Upgrade: https://gw.example/settings/billing/plans?highlight=sandbox.run_code"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v lacks %q", err, want)
		}
	}
}

func TestEntitlementErrorCleansControlCharacters(t *testing.T) {
	c := refusalServer(t, 402, nil, `{"error":"plan_required","message":"pay\u001b[2J now","upgrade_url":"https://gw.example/u\u0007"}`)
	_, err := c.Get("/x")
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\x07") {
		t.Fatalf("control characters reached the message: %q", err)
	}
}

func TestBillingUnavailableCarriesRetryAfter(t *testing.T) {
	c := refusalServer(t, 503, map[string]string{"Retry-After": "12"}, `{"error":"billing_unavailable","message":"try again"}`)
	_, err := c.Get("/x")
	if err == nil || !strings.Contains(err.Error(), "retry after 12s") {
		t.Fatalf("err = %v", err)
	}
}

func TestAnOfflinePrivateNetworkIsExit34(t *testing.T) {
	for _, code := range []string{"network_offline", "target_not_served", "egress_unavailable"} {
		body := `{"ok":false,"error":"HQ is offline: no connector agent connected yet.","network":{"error":"` + code + `","network":"HQ"}}`
		c := refusalServer(t, 503, map[string]string{"Retry-After": "30"}, body)
		resp, err := c.Get("/x")
		var off *NetworkOfflineError
		if !errors.As(err, &off) || resp != nil {
			t.Fatalf("%s: resp = %v, err = %v, want a *NetworkOfflineError", code, resp, err)
		}
		if off.ExitCode() != ExitNetworkOffline || ExitNetworkOffline != 34 {
			t.Errorf("%s: exit code = %d", code, off.ExitCode())
		}
		if msg := off.Error(); !strings.Contains(msg, "HQ is offline") || !strings.Contains(msg, "retry after 30s") {
			t.Errorf("%s: message = %q", code, msg)
		}
	}
}

func TestOtherNetworkFailuresAreNotOffline(t *testing.T) {
	c := refusalServer(t, 503, nil, `{"ok":false,"error":"Private networks are not available on this deployment.","network":{"error":"network_not_configured"}}`)
	resp, err := c.Get("/x")
	if err != nil || resp == nil {
		t.Fatalf("resp = %v, err = %v, want the response untouched", resp, err)
	}
	_ = resp.Body.Close()
}

func TestAnUnacceptedCredentialIsExit5AndNamesTheSignInCommand(t *testing.T) {
	for name, err := range map[string]error{"not signed in": &NotSignedInError{}, "reauth required": &ReauthRequiredError{}} {
		var coded interface{ ExitCode() int }
		if !errors.As(err, &coded) || coded.ExitCode() != ExitNotSignedIn || ExitNotSignedIn != 5 {
			t.Errorf("%s: not exit 5", name)
		}
		if !strings.Contains(err.Error(), "zuano login") {
			t.Errorf("%s: %q does not name the sign-in command", name, err)
		}
	}
	if msg := (&NotSignedInError{}).Error(); !strings.Contains(msg, "ZUANO_API_KEY") || strings.Contains(msg, "Bearer") {
		t.Errorf("message = %q", msg)
	}
}

func TestQuotaExceededOn429IsExit31(t *testing.T) {
	c := refusalServer(t, 429, nil, `{"error":"quota_exceeded","message":"agent runs used up","metric":"agent_runs","limit":100,"resets_at":"2026-10-17T00:00:00Z"}`)
	_, err := c.Get("/x")
	var q *QuotaExceededError
	if !errors.As(err, &q) {
		t.Fatalf("err = %v, want *QuotaExceededError", err)
	}
	if q.ExitCode() != ExitUsageExhausted || q.Metric != "agent_runs" || q.Limit != "100" || q.ResetsAt == "" {
		t.Errorf("quota = %+v", q)
	}
	if !strings.Contains(err.Error(), "metric agent_runs") || !strings.Contains(err.Error(), "limit 100") {
		t.Errorf("message = %q", err)
	}
}

func TestDailyCapIsAQuotaWithAReasonAndAResetTime(t *testing.T) {
	c := refusalServer(t, 402, nil, `{"error":"quota_exceeded","reason":"daily_cap","meter":"tool_calls","message":"Daily tool call limit reached","resets_at":"2026-10-17T00:00:00Z"}`)
	_, err := c.Get("/x")
	var e *EntitlementError
	if !errors.As(err, &e) || e.ExitCode() != ExitUsageExhausted || e.Reason != "daily_cap" || e.ResetsAt != "2026-10-17T00:00:00Z" {
		t.Fatalf("err = %v (%+v)", err, e)
	}
	for _, want := range []string{"Daily tool call limit reached", "quota_exceeded: daily_cap", "resets 2026-10-17T00:00:00Z"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err, want)
		}
	}
}

func TestAnUnverifiedOrgGetsExit30(t *testing.T) {
	c := refusalServer(t, 402, nil, `{"error":"verification_required","message":"Verify your organisation to raise this limit"}`)
	_, err := c.Get("/x")
	var e *EntitlementError
	if !errors.As(err, &e) || e.ExitCode() != ExitPlanRequired {
		t.Fatalf("err = %v", err)
	}
}

func TestOtherResponsesPassThroughWithTheirBodies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unknown 429 code", 429, `{"error":"something_else"}`},
		{"unknown 402 code", 402, `{"error":"something_else"}`},
		{"403 approval", 403, `{"error":"approval_required"}`},
		{"non-JSON 503", 503, `upstream down`},
		{"plain 401", 401, `{"error":"Unauthorized"}`},
		{"200", 200, `{"error":"plan_required"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := refusalServer(t, tc.status, nil, tc.body)
			resp, err := c.Get("/x")
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.status || string(got) != tc.body {
				t.Errorf("status %d body %q, want %d %q", resp.StatusCode, got, tc.status, tc.body)
			}
		})
	}
}

const stepUpRefusal = `{"error":"step_up_required","message":"Confirm this change with your passkey.","step_up":{"action":"policy_change","digest":"d1"},"issues":[{"pointer":"/step_up/action","message":"policy_change"}]}`

// The gateway answers 401; a 403 from an older one is still read as a step-up.
func TestStepUpRequiredWithoutAHandlerIsExit14(t *testing.T) {
	for _, status := range []int{401, 403} {
		c := refusalServer(t, status, nil, stepUpRefusal)
		_, err := c.Get("/x")
		var su *StepUpRequiredError
		if !errors.As(err, &su) || su.ExitCode() != ExitStepUp || su.Action != "policy_change" || su.Digest != "d1" {
			t.Fatalf("%d: err = %v", status, err)
		}
		if !strings.Contains(err.Error(), "policy_change") || !strings.Contains(err.Error(), "console") {
			t.Errorf("%d: message %q names neither the action nor the console", status, err)
		}
	}
}

func TestStepUpHandlerConfirmsAndTheSameRequestIsRetriedOnce(t *testing.T) {
	var calls atomic.Int32
	var retryBody string
	var retryHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, stepUpRefusal)
			return
		}
		retryHeaders = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		retryBody = string(b)
		_, _ = io.WriteString(w, "done")
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "tok")
	var seen StepUpChallenge
	c.SetStepUpHandler(func(_ context.Context, ch StepUpChallenge, _ *Client) error {
		seen = ch
		return nil
	})

	resp, err := c.Post("/act", "application/json", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "done" || retryBody != `{"a":1}` || calls.Load() != 2 {
		t.Errorf("body %q retry body %q calls %d", body, retryBody, calls.Load())
	}
	if retryHeaders.Get("X-Step-Up") != "" || retryHeaders.Get("Authorization") != "Bearer tok" {
		t.Errorf("retry headers = %v", retryHeaders)
	}
	if seen.Action != "policy_change" || seen.Digest != "d1" || seen.Gateway != srv.URL {
		t.Errorf("challenge = %+v", seen)
	}
}

func TestStepUpHandlerFailureStopsWithoutARetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, stepUpRefusal)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "tok")
	boom := errors.New("declined")
	c.SetStepUpHandler(func(context.Context, StepUpChallenge, *Client) error { return boom })
	if _, err := c.Get("/x"); !errors.Is(err, boom) || calls.Load() != 1 {
		t.Fatalf("err = %v after %d calls", err, calls.Load())
	}
}

func TestStepUpIsRetriedOnlyOnce(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, stepUpRefusal)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "tok")
	c.SetStepUpHandler(func(context.Context, StepUpChallenge, *Client) error { return nil })
	_, err := c.Get("/x")
	var su *StepUpRequiredError
	if !errors.As(err, &su) || calls.Load() != 2 {
		t.Fatalf("err = %v after %d calls, want the second refusal returned", err, calls.Load())
	}
}

type fakeSigner struct{ args []string }

func (f *fakeSigner) Proof(method, rawURL, token string) (string, error) {
	f.args = []string{method, rawURL, token}
	return "proof.jwt", nil
}

func TestProofSignerSwitchesTheSchemeToDPoP(t *testing.T) {
	var auth, dpop string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		auth, dpop = r.Header.Get("Authorization"), r.Header.Get("DPoP")
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "tok")
	signer := &fakeSigner{}
	c.SetProofSigner(signer)
	resp, err := c.Get("/api/x?y=1")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if auth != "DPoP tok" || dpop != "proof.jwt" {
		t.Errorf("Authorization %q, DPoP %q", auth, dpop)
	}
	if len(signer.args) != 3 || signer.args[0] != "GET" || signer.args[1] != srv.URL+"/api/x?y=1" || signer.args[2] != "tok" {
		t.Errorf("signer args = %v", signer.args)
	}
}

// A key narrowed to services reads the REST API and is refused a change until
// it is minted with rest:write; the message says what to do instead of
// echoing a bare 403.
func TestAReadOnlyKeyRefusalSaysHowToGetAKeyThatMayChangeThings(t *testing.T) {
	c := refusalServer(t, 403, nil, `{"error":"forbidden","message":"This key is read-only on the REST API. Create a key with the rest:write scope to change things."}`)
	_, err := c.Get("/x")
	var ro *ReadOnlyKeyError
	if !errors.As(err, &ro) {
		t.Fatalf("err = %v, want a *ReadOnlyKeyError", err)
	}
	for _, want := range []string{"read-only", "rest:write", "ZUANO_API_KEY"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q lacks %q", err.Error(), want)
		}
	}
	// The code alone is enough, whatever the wording.
	c = refusalServer(t, 403, nil, `{"error":"rest_read_only","message":"changes need a wider key"}`)
	if _, err := c.Get("/x"); !errors.As(err, &ro) {
		t.Errorf("the code was not recognised: %v", err)
	}
	// Another 403 is not taken for it.
	c = refusalServer(t, 403, nil, `{"error":"forbidden","message":"not your project"}`)
	if _, err := c.Get("/x"); errors.As(err, &ro) {
		t.Errorf("an ordinary 403 became %v", err)
	}
}
