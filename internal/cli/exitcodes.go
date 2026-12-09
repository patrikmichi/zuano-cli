package cli

import (
	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/signing"
)

// Exit statuses without a command of their own yet, named as in the registry
// in docs/reference/gateway-contracts.md.
const (
	exitUsage            = 2
	exitInvalidManifest  = 16
	exitWaitTimeout      = 17
	exitInputInvalid     = 18
	exitRunFailed        = 20
	exitEvalRegression   = 21
	exitEvalInconclusive = 23
	exitEvalThreshold    = 24
	exitDraftConflict    = 25
	exitNetworkOffline   = client.ExitNetworkOffline
	exitNotSignedIn      = client.ExitNotSignedIn
	exitToolChanged      = 43
	exitQuarantined      = 44
	exitA2AChainRefused  = 50
	exitChainKilled      = 51
	exitChainBudget      = 52
	exitAgentCardChanged = 53
	exitSpecInvalid      = 60
	exitSpecUnsupported  = 61
	exitConnectorClash   = 62
	exitQualityGate      = 63

	exitSignatureRequired    = 64
	exitPublisherKeyMissing  = 65
	exitPublisherNotVerified = 66
	exitReviewNotEligible    = 67
	exitNoticeTooShort       = 68
	exitVersionNotWithdrawn  = 69
	exitVerificationFailed   = 70
	exitHandleUnavailable    = 71
	exitAccountNotConnected  = 72
	exitNotConfigured        = 73
)

// exitCodeEntry is one row of the exit-code registry.
type exitCodeEntry struct {
	code int
	name string
}

// exitRegistry is every status the CLI can end with. The table in
// docs/reference/gateway-contracts.md must list exactly these.
var exitRegistry = []exitCodeEntry{
	{0, "ok"},
	{1, "error"},
	{exitUsage, "usage"},
	{signing.ExitContentSignature, "signature_invalid"},
	{exitNotSignedIn, "not_signed_in"},
	{exitDenied, "denied"},
	{exitExpired, "approval_expired"},
	{exitPending, "pending_approval"},
	{client.ExitRateLimited, "rate_limited"},
	{client.ExitStepUp, "step_up_required"},
	{exitPlanStale, "plan_stale"},
	{exitInvalidManifest, "invalid_manifest"},
	{exitWaitTimeout, "wait_timeout"},
	{exitInputInvalid, "input_invalid"},
	{exitRunFailed, "run_failed"},
	{exitEvalRegression, "eval_regression"},
	{exitSessionTooLarge, "session_too_large"},
	{exitEvalInconclusive, "eval_inconclusive"},
	{exitEvalThreshold, "eval_threshold_not_met"},
	{exitDraftConflict, "draft_conflict"},
	{client.ExitPlanRequired, "plan_required"},
	{client.ExitUsageExhausted, "quota_exceeded"},
	{client.ExitBillingDown, "billing_unavailable"},
	{client.ExitSuspended, "suspended"},
	{exitNetworkOffline, "network_offline"},
	{exitPolicyInvalid, "policy_invalid"},
	{exitPolicyConflict, "policy_conflict"},
	{exitPolicyManaged, "policy_managed_in_git"},
	{exitToolChanged, "tool_definition_changed"},
	{exitQuarantined, "upstream_quarantined"},
	{exitBundleInvalid, "evidence_bundle_invalid"},
	{exitKeysMissing, "evidence_keys_missing"},
	{exitScanPending, "scan_pending"},
	{exitA2AChainRefused, "a2a_chain_refused"},
	{exitChainKilled, "chain_killed"},
	{exitChainBudget, "chain_budget_exhausted"},
	{exitAgentCardChanged, "agent_card_changed"},
	{exitSpecInvalid, "spec_invalid"},
	{exitSpecUnsupported, "spec_unsupported"},
	{exitConnectorClash, "connector_conflict"},
	{exitQualityGate, "quality_gate_failed"},
	{exitSignatureRequired, "signature_required"},
	{exitPublisherKeyMissing, "publisher_key_missing"},
	{exitPublisherNotVerified, "publisher_not_verified"},
	{exitReviewNotEligible, "review_not_eligible"},
	{exitNoticeTooShort, "notice_too_short"},
	{exitVersionNotWithdrawn, "version_not_withdrawable"},
	{exitVerificationFailed, "verification_failed"},
	{exitHandleUnavailable, "handle_unavailable"},
	{exitAccountNotConnected, "account_not_connected"},
	{exitNotConfigured, "not_configured"},
}
