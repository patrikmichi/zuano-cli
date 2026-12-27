package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// Process exit statuses for the gateway refusals every command shares.
const (
	// ExitRateLimited is a request rate limit; it clears by waiting. A quota
	// is ExitUsageExhausted.
	ExitRateLimited = 13
	ExitStepUp      = 14
	// ExitPlanRequired is a feature or limit the plan does not include.
	ExitPlanRequired = 30
	// ExitUsageExhausted is a metered allowance or spend cap that is used up.
	ExitUsageExhausted = 31
	ExitBillingDown    = 32
	ExitSuspended      = 33
	// ExitNetworkOffline is a private network with no connector agent online
	// to carry the call.
	ExitNetworkOffline = 34
	// ExitNotSignedIn is a credential the gateway does not accept: the person
	// has to sign in again or supply a valid API key.
	ExitNotSignedIn = 5
)

// codeRestReadOnly is the code of a key that may read the REST API but not
// change anything there.
const codeRestReadOnly = "rest_read_only"

// maxErrorBody bounds how much of a refusal body is read to classify it.
const maxErrorBody = 64 << 10

// Entitlement codes a gateway answers with when billing refuses a request.
const (
	CodePlanRequired        = "plan_required"
	CodeLimitReached        = "limit_reached"
	CodeQuotaExceeded       = "quota_exceeded"
	CodeRateLimited         = "rate_limited"
	CodeSpendCapReached     = "spend_cap_reached"
	CodeBillingUnavailable  = "billing_unavailable"
	CodeOrgSuspended        = "org_suspended"
	CodeVerificationNeeded  = "verification_required"
	CodeSeatSuspended       = "seat_suspended"
	CodeIdentitySuspended   = "identity_suspended"
	CodeIdentityRevoked     = "identity_revoked"
	CodeIdentityExpired     = "identity_expired"
	CodeIdentityRefused     = "identity_refused"
	codeStepUpRequired      = "step_up_required"
	codeReauthRequired      = "reauth_required"
	defaultEntitlementError = "the request is not covered by the organisation's plan"
)

// EntitlementError is a refusal by the gateway's billing gate: HTTP 402, 403
// for a suspended org or seat, and 503 when billing cannot be read.
type EntitlementError struct {
	Status       int
	Code         string
	Message      string
	Feature      string
	Limit        string
	Meter        string
	Current      string
	Max          string
	CurrentPlan  string
	RequiredPlan string
	UpgradeURL   string
	// Reason says which quota ran out, such as daily_cap, allowance_exhausted or meter_cap_reached.
	Reason     string
	ResetsAt   string
	RetryAfter string
	RequestID  string
}

// ExitCode is the process exit status for the refusal.
func (e *EntitlementError) ExitCode() int {
	switch e.Code {
	case CodeQuotaExceeded, CodeSpendCapReached:
		return ExitUsageExhausted
	case CodeBillingUnavailable:
		return ExitBillingDown
	case CodeOrgSuspended, CodeSeatSuspended, CodeIdentitySuspended, CodeIdentityRevoked, CodeIdentityExpired, CodeIdentityRefused:
		return ExitSuspended
	}
	return ExitPlanRequired
}

func (e *EntitlementError) Error() string {
	var b strings.Builder
	msg := textsafe.Clean(e.Message)
	if msg == "" {
		msg = defaultEntitlementError
	}
	b.WriteString(msg)
	fmt.Fprintf(&b, " (%s", e.Code)
	if e.Reason != "" {
		fmt.Fprintf(&b, ": %s", textsafe.Clean(e.Reason))
	}
	if e.CurrentPlan != "" {
		fmt.Fprintf(&b, ", plan %s", textsafe.Clean(e.CurrentPlan))
	}
	if e.RequiredPlan != "" {
		fmt.Fprintf(&b, ", needs %s", textsafe.Clean(e.RequiredPlan))
	}
	b.WriteString(")")
	if e.ResetsAt != "" {
		fmt.Fprintf(&b, "; resets %s", textsafe.Clean(e.ResetsAt))
	}
	if e.RetryAfter != "" {
		fmt.Fprintf(&b, "; retry after %ss", textsafe.Clean(e.RetryAfter))
	}
	if e.UpgradeURL != "" {
		fmt.Fprintf(&b, "\nUpgrade: %s", textsafe.Clean(e.UpgradeURL))
	}
	b.WriteString(requestIDSuffix(textsafe.Clean(e.RequestID)))
	return b.String()
}

// QuotaExceededError is the 429 a gateway answers with when an organisation
// used up a metered quota.
type QuotaExceededError struct {
	Metric    string
	Limit     string
	Message   string
	ResetsAt  string
	RequestID string
}

// RateLimitedError is the 429 a gateway answers with when a caller sends
// requests faster than the rate limit allows. It clears by waiting; a quota
// does not.
type RateLimitedError struct {
	Message    string
	RetryAfter string
	RequestID  string
}

// ExitCode is the process exit status for the refusal.
func (e *RateLimitedError) ExitCode() int { return ExitRateLimited }

func (e *RateLimitedError) Error() string {
	msg := textsafe.Clean(e.Message)
	if msg == "" {
		msg = "rate limited"
	}
	if e.RetryAfter != "" {
		msg += "; retry after " + textsafe.Clean(e.RetryAfter) + "s"
	}
	return msg + requestIDSuffix(textsafe.Clean(e.RequestID))
}

// ExitCode is the process exit status for the refusal.
func (e *QuotaExceededError) ExitCode() int { return ExitUsageExhausted }

func (e *QuotaExceededError) Error() string {
	msg := textsafe.Clean(e.Message)
	if msg == "" {
		msg = "quota exceeded"
	}
	var detail []string
	if e.Metric != "" {
		detail = append(detail, "metric "+textsafe.Clean(e.Metric))
	}
	if e.Limit != "" {
		detail = append(detail, "limit "+textsafe.Clean(e.Limit))
	}
	if e.ResetsAt != "" {
		detail = append(detail, "resets "+textsafe.Clean(e.ResetsAt))
	}
	if len(detail) > 0 {
		msg += " (" + strings.Join(detail, ", ") + ")"
	}
	return msg + requestIDSuffix(textsafe.Clean(e.RequestID))
}

// StepUpRequiredError is the 401 or 403 a gateway answers with when an action
// needs a passkey confirmation from a person first. The passkey is used in a
// signed-in browser, never by the CLI: Action names what is confirmed and
// Digest binds the confirmation to this exact change.
type StepUpRequiredError struct {
	Action string
	Digest string
	// ConfirmURL is the page that confirms this very change, when the gateway
	// made one; it is on the gateway's own origin, which the caller checks.
	ConfirmURL string
	// Refused is set when the person answered the confirmation with no.
	Refused   bool
	RequestID string
}

// ExitCode is the process exit status for the refusal.
func (e *StepUpRequiredError) ExitCode() int { return ExitStepUp }

func (e *StepUpRequiredError) Error() string {
	if e.Refused {
		return "the confirmation was refused in the console, so nothing was changed" + requestIDSuffix(textsafe.Clean(e.RequestID))
	}
	msg := "this action needs a passkey confirmation from a person in the console"
	if e.Action != "" {
		msg = "this action (" + textsafe.Clean(e.Action) + ") needs a passkey confirmation from a person in the console"
	}
	return msg + requestIDSuffix(textsafe.Clean(e.RequestID))
}

// ReauthRequiredError is the 401 a gateway answers with when it no longer
// accepts a session at all, such as one issued before every credential
// carried a principal. Refreshing it cannot help; a new login can.
type ReauthRequiredError struct{}

func (*ReauthRequiredError) Error() string {
	return "the gateway no longer accepts this session: run `" + brand.Cmd("login") + "` to sign in again"
}

// ExitCode is the process exit status for the refusal.
func (*ReauthRequiredError) ExitCode() int { return ExitNotSignedIn }

// NotSignedInError is any 401 the gateway answers with a credential it does
// not accept. It is the one message and exit status every command gives for
// it; it never echoes the credential.
type NotSignedInError struct{}

func (*NotSignedInError) Error() string {
	return "the gateway did not accept the credential: run `" + brand.Cmd("login") + "` to sign in, or set a valid ZUANO_API_KEY"
}

// ExitCode is the process exit status for the refusal.
func (*NotSignedInError) ExitCode() int { return ExitNotSignedIn }

// ReadOnlyKeyError is the 403 a gateway answers with when an API key limited to
// some services, and minted without the rest:write scope, tries to change
// something over the REST API. Reading, and tool calls within its services,
// still work.
type ReadOnlyKeyError struct{ RequestID string }

func (e *ReadOnlyKeyError) Error() string {
	return "this API key is read-only on the REST API, so it cannot change anything there. Create a key with the rest:write scope (Settings, API keys, allow changes through the REST API) and use it as ZUANO_API_KEY, or sign in with `" + brand.Cmd("login") + "`" + requestIDSuffix(textsafe.Clean(e.RequestID))
}

// NetworkOfflineError is the 503 a gateway answers with when a call needs a
// private network that has no connector agent online. It clears when an agent
// reconnects, so a retry after the wait can succeed.
type NetworkOfflineError struct {
	Code       string
	Message    string
	RetryAfter string
	RequestID  string
}

// ExitCode is the process exit status for the refusal.
func (*NetworkOfflineError) ExitCode() int { return ExitNetworkOffline }

func (e *NetworkOfflineError) Error() string {
	msg := textsafe.Clean(e.Message)
	if msg == "" {
		msg = "the private network is offline"
	}
	if e.RetryAfter != "" {
		msg += "; retry after " + textsafe.Clean(e.RetryAfter) + "s"
	}
	return msg + requestIDSuffix(textsafe.Clean(e.RequestID))
}

// offlineNetworkCodes are the network failures where no agent or egress proxy
// could take the call.
var offlineNetworkCodes = map[string]bool{"network_offline": true, "target_not_served": true, "egress_unavailable": true}

// refusalBody is the union of the fields the gateway's refusals carry. Number
// fields are raw because the gateway sends a limit key as text for a plan
// limit and as a number for a quota.
type refusalBody struct {
	Error        string          `json:"error"`
	Message      string          `json:"message"`
	Feature      string          `json:"feature"`
	Limit        json.RawMessage `json:"limit"`
	Meter        string          `json:"meter"`
	Metric       string          `json:"metric"`
	Current      json.RawMessage `json:"current"`
	Max          json.RawMessage `json:"max"`
	CurrentPlan  string          `json:"current_plan"`
	RequiredPlan string          `json:"required_plan"`
	UpgradeURL   string          `json:"upgrade_url"`
	Reason       string          `json:"reason"`
	ResetsAt     string          `json:"resets_at"`
	StepUp       struct {
		Action     string `json:"action"`
		Digest     string `json:"digest"`
		ConfirmURL string `json:"confirm_url"`
		Status     string `json:"status"`
	} `json:"step_up"`
	// Network is present when the failure is on a private network's path.
	Network struct {
		Error string `json:"error"`
	} `json:"network"`
}

func rawText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// classify turns a gateway refusal into a typed error and closes the
// response. Any other response is returned intact.
func classify(resp *http.Response) (*http.Response, error) {
	if refusal := refusalOf(resp); refusal != nil {
		_ = resp.Body.Close()
		return nil, refusal
	}
	return resp, nil
}

// refusalOf recognises a refusal in a 401, 402, 403, 429 or 503 response. It
// reads at most maxErrorBody bytes of the body and puts them back, so the
// caller can still read the whole body of a response that is not a refusal.
func refusalOf(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
	default:
		return nil
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	orig := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), orig), orig}
	if err != nil {
		return nil
	}

	var b refusalBody
	if json.Unmarshal(head, &b) != nil {
		return nil
	}
	id := resp.Header.Get(RequestIDHeader)
	switch {
	case (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && b.Error == codeStepUpRequired:
		return &StepUpRequiredError{Action: b.StepUp.Action, Digest: b.StepUp.Digest, ConfirmURL: b.StepUp.ConfirmURL, Refused: b.StepUp.Status == "refused", RequestID: id}
	case resp.StatusCode == http.StatusForbidden && (b.Error == codeRestReadOnly || strings.Contains(b.Message, "read-only on the REST API") && strings.Contains(b.Message, "rest:write")):
		return &ReadOnlyKeyError{RequestID: id}
	case resp.StatusCode == http.StatusUnauthorized && b.Error == codeReauthRequired:
		return &ReauthRequiredError{}
	case resp.StatusCode == http.StatusServiceUnavailable && offlineNetworkCodes[b.Network.Error]:
		return &NetworkOfflineError{Code: b.Network.Error, Message: b.Error, RetryAfter: resp.Header.Get("Retry-After"), RequestID: id}
	case resp.StatusCode == http.StatusTooManyRequests && b.Error == CodeQuotaExceeded:
		return &QuotaExceededError{Metric: firstNonEmpty(b.Metric, b.Meter), Limit: rawText(b.Limit), Message: b.Message, ResetsAt: b.ResetsAt, RequestID: id}
	case resp.StatusCode == http.StatusTooManyRequests && b.Error == CodeRateLimited:
		return &RateLimitedError{Message: b.Message, RetryAfter: resp.Header.Get("Retry-After"), RequestID: id}
	case isEntitlementCode(resp.StatusCode, b.Error):
		return &EntitlementError{
			Status: resp.StatusCode, Code: b.Error, Message: b.Message, Feature: b.Feature,
			Limit: rawText(b.Limit), Meter: b.Meter, Current: rawText(b.Current), Max: rawText(b.Max),
			CurrentPlan: b.CurrentPlan, RequiredPlan: b.RequiredPlan, UpgradeURL: b.UpgradeURL,
			Reason: b.Reason, ResetsAt: b.ResetsAt, RetryAfter: resp.Header.Get("Retry-After"), RequestID: id,
		}
	}
	return nil
}

func isEntitlementCode(status int, code string) bool {
	switch status {
	case http.StatusPaymentRequired:
		switch code {
		case CodePlanRequired, CodeLimitReached, CodeQuotaExceeded, CodeSpendCapReached, CodeVerificationNeeded:
			return true
		}
	case http.StatusForbidden:
		switch code {
		case CodeOrgSuspended, CodeSeatSuspended, CodeIdentitySuspended, CodeIdentityRevoked, CodeIdentityExpired, CodeIdentityRefused:
			return true
		}
	case http.StatusServiceUnavailable:
		return code == CodeBillingUnavailable
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
