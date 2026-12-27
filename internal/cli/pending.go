package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/keychain"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

const pendingApprovalStatus = "pending_approval"

// pendingApproval is the result of a call the gateway held for a human
// decision instead of running it.
type pendingApproval struct {
	Status     string `json:"status"`
	ApprovalID string `json:"approval_id"`
	Service    string `json:"service"`
	Tool       string `json:"tool"`
	Risk       string `json:"risk"`
	ArgsDigest string `json:"args_digest"`
	ExpiresAt  string `json:"expires_at"`
	// ApprovalURL is the page where a person decides it, when the gateway sent one.
	ApprovalURL string `json:"approval_url"`
	// HeldSeconds is how long the gateway kept the request open for a
	// decision before answering with this pending result.
	HeldSeconds int `json:"held_seconds"`
}

// maxPreferWaitSeconds is the longest wait the gateway honours by default
// (its approval hold maximum); a longer --wait continues by polling.
const maxPreferWaitSeconds = 240

// preferWait is the RFC 7240 header that asks the gateway to hold a call for
// approval open for the decision, at most as long as it would hold it.
func preferWait(total time.Duration) http.Header {
	secs := min(int(total/time.Second), maxPreferWaitSeconds)
	if secs <= 0 {
		return nil
	}
	return http.Header{"Prefer": {"wait=" + strconv.Itoa(secs)}}
}

func parsePending(raw []byte) *pendingApproval {
	var p pendingApproval
	if json.Unmarshal(raw, &p) != nil || p.Status != pendingApprovalStatus {
		return nil
	}
	if p.ApprovalID == "" {
		// The a2a message route nests the approval: {status, approval, message}.
		var nested struct {
			Approval pendingApproval `json:"approval"`
		}
		if json.Unmarshal(raw, &nested) != nil || nested.Approval.ApprovalID == "" {
			return nil
		}
		p = nested.Approval
		p.Status = pendingApprovalStatus
	}
	return &p
}

// pendingFromREST recognises the HTTP 202 a REST /call answers with.
func pendingFromREST(status int, body []byte) *pendingApproval {
	if status != http.StatusAccepted {
		return nil
	}
	return parsePending(body)
}

// pendingFromResult recognises a held call in an MCP tool result: the
// structured content, or the JSON text of the first block for a server that
// sends only content.
func pendingFromResult(r *mcpToolResult) *pendingApproval {
	if r.IsError {
		return nil
	}
	if len(r.StructuredContent) > 0 {
		return parsePending(r.StructuredContent)
	}
	if len(r.Content) > 0 {
		if text, ok := contentBlockText(r.Content[0]); ok {
			return parsePending([]byte(text))
		}
	}
	return nil
}

// callOpts holds what a tool call does about a held call.
type callOpts struct {
	wait    bool
	waitFor time.Duration
	// jsonArgs are --arg-json key=<json> pairs, sent with their JSON types.
	jsonArgs []string
	// files are --file param=@path pairs, uploaded before the call; saveFiles
	// is the directory --save-files writes the result's files to.
	files     []string
	saveFiles string
	// noBrowser, in and interactive describe who can answer an approval link:
	// --no-browser, where a confirmation is read from, and whether a person is
	// at the keyboard.
	noBrowser   bool
	in          io.Reader
	interactive bool
}

// addWaitFlag registers --wait. A bare --wait waits the default time; a
// limit is given as --wait=SECONDS.
func addWaitFlag(cmd *cobra.Command, v *string) {
	cmd.Flags().StringVar(v, "wait", "", "If the gateway holds the call for approval, wait for the decision and print the result; limit in seconds or a duration (--wait=90)")
	cmd.Flags().Lookup("wait").NoOptDefVal = strconv.Itoa(defaultWaitSeconds)
}

func callOptsFor(cmd *cobra.Command, wait string) (callOpts, error) {
	if !cmd.Flags().Changed("wait") {
		return callOpts{}, nil
	}
	d, err := parseWaitTimeout(wait)
	if err != nil {
		return callOpts{}, err
	}
	return callOpts{wait: true, waitFor: d}, nil
}

// approvalLink is the page where the held call is decided: the one the gateway
// named if it is on the gateway's own origin, otherwise the gateway's approval
// page for the id.
func approvalLink(c *client.Client, p *pendingApproval) string {
	if u, err := url.Parse(p.ApprovalURL); err == nil && p.ApprovalURL != "" {
		if u.IsAbs() {
			if base, berr := url.Parse(c.GatewayURL); berr == nil && u.Scheme == base.Scheme && u.Host == base.Host && u.User == nil {
				return textsafe.Clean(u.String())
			}
		} else if link, err := gatewayLink(c.GatewayURL, p.ApprovalURL); err == nil {
			return textsafe.Clean(link)
		}
	}
	return textsafe.Clean(strings.TrimRight(c.GatewayURL, "/") + "/approvals/" + url.PathEscape(p.ApprovalID))
}

// handlePending reports a held call and exits with the code for "still
// pending", or with --wait collects the result like `zuano approvals wait`.
func handlePending(parent context.Context, c *client.Client, p *pendingApproval, jsonOut bool, o callOpts, out io.Writer) error {
	if !o.wait {
		if !jsonOut {
			fmt.Fprintln(out, "Approval required: this call is held until a human decides it.")
			if c.Profile() == keychain.ProfileHuman {
				fmt.Fprintln(out, "Personal CLI sessions follow the same approvals as agents; only a browser session runs writes unasked.")
			}
			fmt.Fprintf(out, "  approval: %s\n  call:     %s %s\n  risk:     %s\n  expires:  %s\n", p.ApprovalID, p.Service, p.Tool, p.Risk, p.ExpiresAt)
			if p.HeldSeconds > 0 {
				fmt.Fprintf(out, "  waited:   %ds for a decision before answering\n", p.HeldSeconds)
			}
			fmt.Fprintf(out, "Approve it at %s\n", approvalLink(c, p))
			fmt.Fprintf(out, "or decide it with `%s`, then collect the result with `%s`, or repeat the call with --wait.\n", brand.Cmd("approvals approve "+p.ApprovalID), brand.Cmd("approvals wait "+p.ApprovalID))
		}
		return &ExitError{Code: exitPending}
	}
	// The time the gateway already held the request counts against --wait.
	remaining := max(o.waitFor-time.Duration(p.HeldSeconds)*time.Second, 0)
	if !jsonOut {
		fmt.Fprintf(os.Stderr, "Approval %s required (%s, expires %s). Approve it at %s\nWaiting up to %s for a decision...\n", p.ApprovalID, p.Risk, p.ExpiresAt, approvalLink(c, p), remaining)
	}
	return waitForApproval(parent, c, p.ApprovalID, remaining, out, jsonOut)
}
