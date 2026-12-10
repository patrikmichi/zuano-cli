package cli

import (
	"encoding/json"
	"github.com/patrikmichi/zuano-cli/internal/client"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	mcpDone       = `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"refund done"}]}}`
	mcpHeldAfter  = `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}],"structuredContent":{"status":"pending_approval","approval_id":"apr_1","service":"stripe","tool":"create_refund","risk":"destructive","expires_at":"2026-10-22T12:15:00.000Z","held_seconds":45}}}`
	mcpHeldNoHeld = `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}],"structuredContent":{"status":"pending_approval","approval_id":"apr_1","service":"stripe","tool":"create_refund","risk":"destructive","expires_at":"2026-10-22T12:15:00.000Z"}}}`
)

// holdGateway answers tools/call with callReply and records the Prefer header
// of each call and the timeout of each await.
type holdGateway struct {
	mu       sync.Mutex
	prefer   []string
	toolN    int
	awaitS   []int
	awaitOut string
}

func newHoldGateway(t *testing.T, callReply string) *holdGateway {
	t.Helper()
	g := &holdGateway{awaitOut: `{"status":"approved","approval_id":"apr_1","executed":true,"result":{"content":[{"type":"text","text":"refund done"}]}}`}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/api/stripe/mcp":
			var rpc struct {
				Method string `json:"method"`
			}
			_ = json.Unmarshal(raw, &rpc)
			switch rpc.Method {
			case "tools/call":
				g.toolN++
				g.prefer = append(g.prefer, r.Header.Get("Prefer"))
				_, _ = io.WriteString(w, strings.ReplaceAll(callReply, "{{gateway}}", srv.URL))
			case "initialize":
				if r.Header.Get("Prefer") != "" {
					t.Errorf("initialize carries Prefer: %q", r.Header.Get("Prefer"))
				}
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{}}`)
			default:
				w.WriteHeader(http.StatusAccepted)
			}
		case "/api/approvals/apr_1/await":
			var body struct {
				Timeout int `json:"timeout_s"`
			}
			_ = json.Unmarshal(raw, &body)
			g.awaitS = append(g.awaitS, body.Timeout)
			_, _ = io.WriteString(w, g.awaitOut)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	t.Setenv("ZUANO_AGENT", "")
	awaitRetryDelay = time.Millisecond
	t.Cleanup(func() { awaitRetryDelay = time.Second })
	return g
}

func TestCallHold_WaitAsksTheGatewayToHoldTheCallAndAResultInTheWindowIsOneRequest(t *testing.T) {
	g := newHoldGateway(t, mcpDone)
	out, err := runCommand(t, CallCmd(), "stripe", "create_refund", "--wait=2m")
	if err != nil || !strings.Contains(out, "refund done") {
		t.Fatalf("%q, %v", out, err)
	}
	if g.toolN != 1 || len(g.awaitS) != 0 || g.prefer[0] != "wait=120" {
		t.Errorf("tools/call %d times, awaits %v, Prefer %q: want one call asking for 120 seconds and no poll", g.toolN, g.awaitS, g.prefer)
	}
}

func TestCallHold_ThePreferHeaderIsCappedAndAbsentWithoutWait(t *testing.T) {
	g := newHoldGateway(t, mcpDone)
	for _, args := range [][]string{{"--wait=10m"}, {"--wait=0"}, {}} {
		if _, err := runCommand(t, CallCmd(), append([]string{"stripe", "create_refund"}, args...)...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if got := strings.Join(g.prefer, "|"); got != "wait=240||" {
		t.Errorf("Prefer headers = %q, want the cap, then none for --wait=0 and none without --wait", got)
	}
}

func TestCallHold_AHeldResultReportsHowLongTheGatewayWaitedAndStaysPending(t *testing.T) {
	g := newHoldGateway(t, mcpHeldAfter)
	out, err := runCommand(t, CallCmd(), "stripe", "create_refund")
	if exitCodeOf(err) != exitPending || !strings.Contains(out, "waited:   45s for a decision before answering") {
		t.Fatalf("exit %d, %q", exitCodeOf(err), out)
	}
	if g.prefer[0] != "" {
		t.Errorf("a call without --wait sent Prefer: %q", g.prefer[0])
	}
	out, err = runCommand(t, CallCmd(), "stripe", "create_refund", "--json")
	if exitCodeOf(err) != exitPending || !strings.Contains(out, `"held_seconds":45`) {
		t.Errorf("--json keeps held_seconds: exit %d, %q", exitCodeOf(err), out)
	}
}

func TestCallHold_APendingAnswerAfterTheWindowContinuesWithTheRestOfTheWait(t *testing.T) {
	g := newHoldGateway(t, mcpHeldAfter)
	out, err := runCommand(t, CallCmd(), "stripe", "create_refund", "--wait=60")
	if err != nil || !strings.Contains(out, "refund done") {
		t.Fatalf("%q, %v", out, err)
	}
	if g.toolN != 1 || len(g.awaitS) != 1 || g.awaitS[0] > 15 || g.awaitS[0] < 13 {
		t.Errorf("tools/call %d times, awaits %v: want one call and one await of the 15 seconds left", g.toolN, g.awaitS)
	}
}

func TestCallHold_ThePendingResultKeepsTheExitCodesWithoutHeldSeconds(t *testing.T) {
	newHoldGateway(t, mcpHeldNoHeld)
	if out, err := runCommand(t, CallCmd(), "stripe", "create_refund"); exitCodeOf(err) != exitPending || strings.Contains(out, "waited:") {
		t.Errorf("exit %d, %q", exitCodeOf(err), out)
	}
	g := newHoldGateway(t, mcpHeldNoHeld)
	g.awaitOut = `{"status":"denied","approval_id":"apr_1","approver":"boss@example.com"}`
	if _, err := runCommand(t, CallCmd(), "stripe", "create_refund", "--wait=30"); exitCodeOf(err) != exitDenied {
		t.Errorf("denied while waiting: exit %d", exitCodeOf(err))
	}
}

func TestCallHold_ARequiredApprovalGivesTheLinkTheCommandsTheExitAndTheBodyUnderJSON(t *testing.T) {
	// The gateway's pending result names the approval page on its own origin; a REST answer names none.
	withLink := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{}"}],"structuredContent":{"status":"pending_approval","approval_id":"apr_1","service":"stripe","tool":"create_refund","risk":"destructive","args_digest":"d","expires_at":"2026-10-22T12:15:00.000Z","notified":["inbox"],"approval_url":"{{gateway}}/approvals/apr_1"},"isError":false}}`
	for name, reply := range map[string]string{"with the gateway's link": withLink, "without a link": mcpHeldNoHeld} {
		g := newHoldGateway(t, reply)
		out, err := runCommand(t, CallCmd(), "stripe", "create_refund")
		if exitCodeOf(err) != exitPending {
			t.Fatalf("%s: exit %d, %v", name, exitCodeOf(err), err)
		}
		for _, want := range []string{"Approval required", "apr_1", "destructive", "Approve it at ", "/approvals/apr_1", "zuano approvals wait apr_1", "--wait"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output lacks %q:\n%s", name, want, out)
			}
		}
		out, err = runCommand(t, CallCmd(), "stripe", "create_refund", "--json")
		if exitCodeOf(err) != exitPending || !strings.Contains(out, `"approval_id":"apr_1"`) || strings.Contains(out, "Approval required") {
			t.Errorf("%s --json: exit %d, %q", name, exitCodeOf(err), out)
		}
		_ = g
	}
}

func TestApprovalLinkStaysOnTheGatewaysOrigin(t *testing.T) {
	c := &client.Client{GatewayURL: "https://gw.example.com"}
	for url, want := range map[string]string{
		"https://gw.example.com/approvals/a1": "https://gw.example.com/approvals/a1",
		"/approvals/a1":                       "https://gw.example.com/approvals/a1",
		"https://evil.example/approvals/a1":   "https://gw.example.com/approvals/a1",
		"//evil.example/x":                    "https://gw.example.com/approvals/a1",
		"":                                    "https://gw.example.com/approvals/a1",
	} {
		if got := approvalLink(c, &pendingApproval{ApprovalID: "a1", ApprovalURL: url}); got != want {
			t.Errorf("%q -> %q, want %q", url, got, want)
		}
	}
}

func TestCallHold_ADeniedApprovalOnASingleCallExitsDenied(t *testing.T) {
	for name, reply := range map[string]string{
		"reason in the error data": `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"Approval apr_1 was denied by ann@example.com","data":{"reason":"approval_refused"}}}`,
		"reason on the error":      `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"Approval apr_1 was denied by ann@example.com","reason":"approval_refused"}}`,
	} {
		newHoldGateway(t, reply)
		_, err := runCommand(t, CallCmd(), "stripe", "create_refund")
		if exitCodeOf(err) != exitDenied || err == nil || !strings.Contains(err.Error(), "denied by ann@example.com") {
			t.Errorf("%s: exit %d, %v", name, exitCodeOf(err), err)
		}
	}
	newHoldGateway(t, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"boom"}}`)
	if _, err := runCommand(t, CallCmd(), "stripe", "create_refund"); exitCodeOf(err) != 1 {
		t.Errorf("an error without a reason must keep exit 1: %d", exitCodeOf(err))
	}
}

func TestCallHold_RefusalsOfAnApprovalNobodyCouldDecide(t *testing.T) {
	for name, tc := range map[string]struct {
		reason, message string
		exit            int
	}{
		"denied or used":        {"approval_refused", "Approval apr_1 was denied", exitDenied},
		"nobody could decide":   {"approval_undecidable", "No approver is allowed to decide this call. Add an approver or relax the route.", exitDenied},
		"key tied to no member": {"key_not_tied_to_member", "This key belongs to no member. Replace it with a new key.", exitDenied},
		"approvers unavailable": {"approvers_unavailable", "Approvers could not be looked up; try again shortly.", 1},
	} {
		newHoldGateway(t, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"`+tc.message+`","data":{"reason":"`+tc.reason+`"}}}`)
		_, err := runCommand(t, CallCmd(), "stripe", "create_refund")
		if exitCodeOf(err) != tc.exit || err == nil || err.Error() != tc.message {
			t.Errorf("%s: exit %d, %v", name, exitCodeOf(err), err)
		}
	}
	// Whatever the sentence says, the reason decides: a sentence alone is never matched.
	newHoldGateway(t, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"Approvers could not be looked up"}}`)
	if _, err := runCommand(t, CallCmd(), "stripe", "create_refund"); exitCodeOf(err) != 1 {
		t.Errorf("a sentence without a reason: exit %d", exitCodeOf(err))
	}
}

func TestPolicyRefusalReadsTheRestReasonBesideTheError(t *testing.T) {
	for reason, want := range map[string]int{"approval_undecidable": exitDenied, "key_not_tied_to_member": exitDenied, "approvers_unavailable": 1} {
		err := policyRefusal([]byte(`{"ok":false,"error":"the sentence","reason":"`+reason+`"}`), nil)
		if exitCodeOf(err) != want || err == nil || err.Error() != "the sentence" {
			t.Errorf("%s: exit %d, %v", reason, exitCodeOf(err), err)
		}
	}
}
