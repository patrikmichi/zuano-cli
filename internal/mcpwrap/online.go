package mcpwrap

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/patrikmichi/zuano-cli/internal/signing"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// Reply is a gateway response.
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
}

// API is how the online governor reaches the gateway.
type API interface {
	Exchange(ctx context.Context, method, path string, body any) (Reply, error)
}

type sessionPin struct {
	Kind       string     `json:"kind"`
	Name       string     `json:"name"`
	Hash       string     `json:"hash"`
	State      string     `json:"state"`
	Risk       string     `json:"risk"`
	Definition Definition `json:"definition"`
}

type session struct {
	// SessionID binds what the machine sends next to the package it started
	// with. A gateway that predates it sends none.
	SessionID string `json:"sessionId"`
	Upstream  struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	} `json:"upstream"`
	Status   string `json:"status"`
	AdminURL string `json:"adminUrl"`
	Settings struct {
		OnDefinitionChange string   `json:"onDefinitionChange"`
		Offline            string   `json:"offline"`
		Unknown            string   `json:"unknown"`
		DenyTools          []string `json:"denyTools"`
		FastReads          bool     `json:"fastReads"`
	} `json:"settings"`
	Pins []sessionPin `json:"pins"`
}

// Refusal is the gateway's refusal to let a server run at all.
type Refusal struct{ Reason, Message string }

func (r *Refusal) Error() string { return r.Message }

// What a signed firewall document is for. The gateway signs the purpose inside
// the body, so a document made for one use does not verify as another.
const (
	PurposeSession  = "fw-session"
	PurposeSnapshot = "fw-snapshot"
)

// OnlineGovernor governs a server through the gateway: pins, policy,
// approvals, DLP and audit are the gateway's.
type OnlineGovernor struct {
	API API
	// Verify checks that a reply is signed by a pinned firewall key for the
	// purpose it is used for (PurposeSession or PurposeSnapshot).
	Verify func(r Reply, purpose string) error
	// Upstream is the server's slug in the gateway, when the agent's config
	// names one.
	Upstream    string
	Fingerprint string
	PackageSpec string
	InstallID   string
	AgentID     string
	// Screen is gateway (arguments and results go to the gateway) or local
	// (only digests and local findings do).
	Screen string
	Logf   func(format string, args ...any)
	// Now and FlushEvery exist for tests; they default to the clock and ten seconds.
	Now        func() time.Time
	FlushEvery time.Duration

	fast      sync.Mutex
	snap      *policySnapshot
	snapUntil time.Time
	queue     []map[string]any
	retryAt   time.Time
	stop      chan struct{}
	stopped   chan struct{}

	mu         sync.Mutex
	sess       session
	pins       map[string]sessionPin
	seen       map[string]bool
	sessionRef string
	openedAt   time.Time
	// reopenMu keeps two calls that both met a changed package from opening
	// two sessions.
	reopenMu sync.Mutex
	// generation counts the sessions opened; a decision made under one
	// generation is not carried out under another.
	generation int
}

// sessionLife is how long the gateway keeps a session id; the shim opens a new
// session a little before that.
const sessionLife = 24*time.Hour - time.Hour

func (g *OnlineGovernor) logf(format string, args ...any) {
	if g.Logf != nil {
		g.Logf(format, args...)
	}
}

func randomID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Start opens the session and takes the signed pin set.
func (g *OnlineGovernor) Start(ctx context.Context) error {
	g.sessionRef, g.seen = randomID(), map[string]bool{}
	sess, pins, err := g.openSession(ctx)
	if err != nil {
		return err
	}
	if sess.Status == "quarantined" {
		return &Refusal{Reason: "upstream_quarantined", Message: "this server is quarantined by your organisation" + suffixURL(sess.AdminURL)}
	}
	if sess.Status == "unknown" && sess.Settings.Unknown == "deny" {
		return fmt.Errorf("this server is not known to the firewall and your organisation does not allow unknown servers; ask an administrator%s", suffixURL(sess.AdminURL))
	}
	g.mu.Lock()
	g.sess, g.pins, g.openedAt = sess, pins, g.now()
	g.mu.Unlock()
	if sess.Settings.FastReads {
		g.startFlusher()
	}
	return nil
}

// openSession asks the gateway for a session and its signed pin set.
func (g *OnlineGovernor) openSession(ctx context.Context) (session, map[string]sessionPin, error) {
	var sess session
	r, err := g.API.Exchange(ctx, http.MethodPost, "/api/fw/local/session", map[string]any{
		"slug": g.Upstream, "fingerprint": g.Fingerprint, "packageSpec": g.PackageSpec, "installId": g.InstallID, "agentId": g.AgentID,
	})
	if err != nil {
		return sess, nil, fmt.Errorf("open a firewall session: %w", err)
	}
	if r.Status < 200 || r.Status > 299 {
		return sess, nil, fmt.Errorf("the gateway refused the firewall session (HTTP %d)", r.Status)
	}
	if g.Verify != nil {
		if err := g.Verify(r, PurposeSession); err != nil {
			return sess, nil, err
		}
	}
	if err := json.Unmarshal(r.Body, &sess); err != nil {
		return sess, nil, fmt.Errorf("the firewall session could not be read: %w", err)
	}
	pins := map[string]sessionPin{}
	for _, p := range sess.Pins {
		if p.Kind == "tool" && p.State == "active" {
			pins[p.Name] = p
		}
	}
	return sess, pins, nil
}

// current is the session and pins as they are now; a reopened session
// replaces both, so readers take a copy.
func (g *OnlineGovernor) current() (session, map[string]sessionPin) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sess, g.pins
}

// reopen opens a new session, unless another call already replaced the one
// that was refused (stale is its id; empty for a gateway that sends none).
func (g *OnlineGovernor) reopen(ctx context.Context, stale string) error {
	g.reopenMu.Lock()
	defer g.reopenMu.Unlock()
	if sess, _ := g.current(); stale != "" && sess.SessionID != stale {
		return nil
	}
	sess, pins, err := g.openSession(ctx)
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.sess, g.pins, g.openedAt = sess, pins, g.now()
	g.generation++
	g.mu.Unlock()
	return nil
}

func changedMessage(code string) string {
	if code == "upstream_changed" {
		return "this server changed since it was approved (another package or another machine); an administrator must review and approve it again"
	}
	return "this server's program changed since it was approved; an administrator must approve it before it runs"
}

// conflictCode is the code of a 409 that means the session no longer fits the
// server, or "".
func conflictCode(r Reply) string {
	if r.Status != http.StatusConflict {
		return ""
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	if e.Error == "package_changed" || e.Error == "upstream_changed" {
		return e.Error
	}
	return ""
}

// send posts a request that belongs to the session: it carries the session id
// and the upstream id, and a session about to expire, or refused as for
// another package, is replaced once. With resend the same request goes out
// again on the new session; without it the caller rebuilds the request
// (reopened is true) because what it holds came from the old session. After a
// second refusal, or with canReopen false, the reply stands and the caller says
// what happened.
func (g *OnlineGovernor) send(ctx context.Context, path string, body map[string]any, resend, canReopen bool) (r Reply, reopened bool, err error) {
	for attempt := 0; ; attempt++ {
		sess, _ := g.current()
		if canReopen && sess.SessionID != "" && g.now().Sub(g.openedAtTime()) > sessionLife && !reopened {
			if err := g.reopen(ctx, sess.SessionID); err != nil {
				return Reply{}, false, err
			}
			reopened = true
			if !resend {
				return Reply{}, true, nil
			}
			sess, _ = g.current()
		}
		body["upstream"] = sess.Upstream.ID
		if sess.SessionID != "" {
			body["sessionId"] = sess.SessionID
		} else {
			delete(body, "sessionId")
		}
		r, err = g.API.Exchange(ctx, http.MethodPost, path, body)
		if err != nil || conflictCode(r) == "" || attempt > 0 || reopened || !canReopen {
			return r, reopened, err
		}
		if err := g.reopen(ctx, sess.SessionID); err != nil {
			return r, false, err
		}
		reopened = true
		if !resend {
			return r, true, nil
		}
	}
}

func (g *OnlineGovernor) openedAtTime() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.openedAt
}

func suffixURL(u string) string {
	if u == "" {
		return ""
	}
	return " (" + u + ")"
}

func deniedBy(sess session, tool string) bool {
	for _, glob := range sess.Settings.DenyTools {
		if ok, _ := path.Match(glob, tool); ok {
			return true
		}
	}
	return false
}

// Tools serves the gateway's pinned definitions for the tools the server
// still lists unchanged, and reports the differences. When the report shows the
// session belongs to another package, a new session is opened once and the
// tools are compared with its pins and reported again.
func (g *OnlineGovernor) Tools(ctx context.Context, live []Definition, final bool) ([]Definition, error) {
	var served []Definition
	for round := 0; ; round++ {
		var changes []map[string]any
		g.mu.Lock()
		sess, pins := g.sess, g.pins
		served = nil
		for _, def := range live {
			name := nameOf(def)
			hash, err := DefHash(def)
			if name == "" || err != nil {
				continue
			}
			g.seen[name] = true
			pin, ok := pins[name]
			switch {
			case !ok:
				changes = append(changes, map[string]any{"kind": "tool", "name": name, "change": "added", "newHash": hash, "definition": def})
			case pin.Hash != hash:
				changes = append(changes, map[string]any{"kind": "tool", "name": name, "change": "modified", "oldHash": pin.Hash, "newHash": hash, "definition": def})
				if sess.Settings.OnDefinitionChange == "warn" && !deniedBy(sess, name) {
					served = append(served, cleanDefinition(pin.Definition).(map[string]any))
				}
			case !deniedBy(sess, name):
				served = append(served, cleanDefinition(pin.Definition).(map[string]any))
			}
		}
		if final {
			for name, pin := range pins {
				if !g.seen[name] {
					changes = append(changes, map[string]any{"kind": "tool", "name": name, "change": "removed", "oldHash": pin.Hash})
				}
			}
		}
		g.mu.Unlock()
		if len(changes) == 0 {
			break
		}
		r, reopened, err := g.send(ctx, "/api/fw/local/changes", map[string]any{"packageSpec": g.PackageSpec, "changes": changes}, false, round == 0)
		if reopened && round == 0 && err == nil {
			continue
		}
		if err != nil {
			g.logf("the changes could not be reported to the gateway: %v", err)
		} else if code := conflictCode(r); code != "" {
			g.logf("%s", changedMessage(code))
		}
		for _, c := range changes {
			g.logf("tool %v %v: hidden until an administrator reviews it", c["name"], c["change"])
		}
		break
	}
	if final {
		g.mu.Lock()
		g.seen = map[string]bool{}
		g.mu.Unlock()
	}
	return served, nil
}

func digestOf(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:])
	}
	canon, err := signing.CanonicalJSON(v)
	if err != nil {
		canon = raw
	}
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:])
}

// Call asks the gateway; when it cannot be reached, the setting decides. A
// decision is made against one session. If the session is replaced on the way
// (the gateway says the package changed, or the old one ran out) the call is
// not sent on the new one as it stands: every local check is made again
// against the new session, and the tool's definition must still be the one
// the first session approved.
func (g *OnlineGovernor) Call(ctx context.Context, tool string, args json.RawMessage) (Decision, error) {
	var first *sessionPin
	for attempt := 0; ; attempt++ {
		g.mu.Lock()
		sess, pins, gen := g.sess, g.pins, g.generation
		g.mu.Unlock()
		pin, pinned := pins[tool]
		if sess.Status != "active" && sess.Status != "" {
			return Decision{Kind: "pending", Message: "The server is waiting for an administrator" + suffixURL(sess.AdminURL) + ".", URL: sess.AdminURL}, nil
		}
		if !pinned || deniedBy(sess, tool) {
			return Decision{Kind: "deny", Reason: "tool_not_pinned", Message: "this tool is not approved"}, nil
		}
		if first != nil && pin.Hash != first.Hash {
			return Decision{Kind: "deny", Reason: "tool_changed", Message: "this tool's definition changed with the new session; an administrator must approve it again"}, nil
		}
		if first == nil {
			p := pin
			first = &p
		}
		scr := g.screenArguments(pin, args)
		if scr.refusal != nil {
			return *scr.refusal, nil
		}
		d, ok := g.fastRead(ctx, tool, pin, args)
		if g.generationNow() != gen {
			if attempt > 0 {
				return Decision{Kind: "deny", Reason: "package_changed", Message: changedMessage("package_changed")}, nil
			}
			continue
		}
		if ok {
			return d, nil
		}
		d, again, err := g.callGateway(ctx, sess, pin, tool, args, scr, attempt == 0)
		if again {
			continue
		}
		return d, err
	}
}

func (g *OnlineGovernor) generationNow() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.generation
}

// callGateway sends the call. again is true when a new session was opened and
// the caller has to check everything against it before sending anything.
func (g *OnlineGovernor) callGateway(ctx context.Context, sess session, pin sessionPin, tool string, args json.RawMessage, scr argScreen, canReopen bool) (d Decision, again bool, err error) {
	digestFirst := g.digestFirst()
	d, again, err = g.exchangeCall(ctx, sess, pin, g.callBody(tool, args, scr, digestFirst), canReopen)
	if err == nil && !again && digestFirst && g.Screen == "auto" && needsArguments(d) {
		return g.exchangeCall(ctx, sess, pin, g.callBody(tool, args, scr, false), canReopen)
	}
	return d, again, err
}

func (g *OnlineGovernor) digestFirst() bool { return g.Screen == "local" || g.Screen == "auto" }

// argScreen is the outcome of screening a call's arguments here. A digest-only
// call whose arguments hold a finding the gateway would refuse it for is
// refused here instead, by rule name, whatever path it would have taken.
type argScreen struct {
	findings []Finding
	ok       bool
	refusal  *Decision
}

func (g *OnlineGovernor) screenArguments(pin sessionPin, args json.RawMessage) argScreen {
	if !g.digestFirst() {
		return argScreen{}
	}
	findings, ok := ScreenArguments(args, schemaProperties(pin.Definition))
	if !ok {
		return argScreen{}
	}
	if f, bad := aboveMedium(findings); bad {
		where := ""
		if f.Path != "" {
			where = " at " + textsafe.Clean(f.Path)
		}
		return argScreen{refusal: &Decision{Kind: "deny", Reason: "denied_by_policy", Message: "the arguments hold " + textsafe.Clean(f.Rule) + where + ", which a call that sends only a digest may not carry"}}
	}
	return argScreen{findings: findings, ok: true}
}

// callBody is what a call sends. A digest-only body carries the findings of
// screening the arguments, or none at all when they could not be screened,
// since an empty list would claim they were.
func (g *OnlineGovernor) callBody(tool string, args json.RawMessage, scr argScreen, digestOnly bool) map[string]any {
	body := map[string]any{"tool": tool, "sessionRef": g.sessionRef, "canApplyRedaction": true}
	if !digestOnly {
		body["arguments"] = args
		return body
	}
	body["argumentsDigest"] = digestOf(args)
	if scr.ok {
		body["localFindings"] = scr.findings
	}
	return body
}

// needsArguments is a refusal because a rule has to read the arguments.
func needsArguments(d Decision) bool {
	return d.Kind == "deny" && d.Reason == "denied_by_policy" && strings.Contains(d.Message, "without its arguments")
}

// exchangeCall sends one call body and reads the decision. again is true when a
// new session was opened and the caller has to check everything against it
// before sending anything.
func (g *OnlineGovernor) exchangeCall(ctx context.Context, sess session, pin sessionPin, body map[string]any, canReopen bool) (d Decision, again bool, err error) {
	r, reopened, err := g.send(ctx, "/api/fw/local/calls", body, false, canReopen)
	if err == nil && reopened {
		return Decision{}, true, nil
	}
	if code := conflictCode(r); err == nil && code != "" {
		return Decision{Kind: "deny", Reason: code, Message: changedMessage(code)}, false, nil
	}
	if err != nil || r.Status < 200 || r.Status > 299 {
		if sess.Settings.Offline == "allow_read_pinned" && pin.Risk == "read" {
			return Decision{Kind: "allow", CallID: "local-" + randomID()}, false, nil
		}
		reason := "gateway_unreachable"
		if err == nil {
			err = fmt.Errorf("HTTP %d", r.Status)
		}
		return Decision{Kind: "deny", Reason: reason, Message: "the gateway could not be asked (" + err.Error() + ")"}, false, nil
	}
	var out struct {
		Decision   string          `json:"decision"`
		CallID     string          `json:"callId"`
		Reason     string          `json:"reason"`
		Message    string          `json:"message"`
		ApprovalID string          `json:"approval_id"`
		URL        string          `json:"url"`
		Arguments  json.RawMessage `json:"arguments"`
		Rules      []string        `json:"rules"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil {
		return Decision{}, false, errors.New("the gateway's decision could not be read")
	}
	if out.Decision == "redact" && !isObject(out.Arguments) {
		// The gateway has decided the call; say it will not run, so its approval is settled.
		if out.CallID != "" {
			_, _ = g.API.Exchange(ctx, http.MethodPost, "/api/fw/local/calls/"+out.CallID+"/result", map[string]any{"error": true, "content": json.RawMessage(`{"isError":true,"content":[]}`)})
		}
		return Decision{Kind: "deny", Reason: "invalid_arguments", Message: "the firewall asked for the arguments to be changed but did not send usable changed arguments, so the call was not made"}, false, nil
	}
	switch out.Decision {
	case "allow", "deny", "pending", "redact":
		return Decision{Rules: out.Rules, Kind: out.Decision, CallID: out.CallID, Reason: out.Reason, Message: out.Message, ApprovalID: out.ApprovalID, URL: out.URL, Arguments: out.Arguments}, false, nil
	}
	return Decision{}, false, fmt.Errorf("the gateway answered %q", out.Decision)
}

// Result sends the result for screening; a result that cannot be checked is
// withheld.
func (g *OnlineGovernor) Result(ctx context.Context, d Decision, tool string, result json.RawMessage, isErr bool) (ResultDecision, error) {
	if g.isFast(d) {
		return g.fastResult(d, tool, result, isErr), nil
	}
	if strings.HasPrefix(d.CallID, "local-") {
		return ResultDecision{Kind: "allow"}, nil
	}
	body := map[string]any{"error": isErr}
	if g.Screen == "local" {
		var findings []Finding
		for _, t := range resultTexts(result) {
			findings = append(findings, ScreenText(t)...)
		}
		body["digest"], body["localFindings"] = digestOf(result), findings
	} else {
		body["content"] = result
	}
	r, err := g.API.Exchange(ctx, http.MethodPost, "/api/fw/local/calls/"+d.CallID+"/result", body)
	if err != nil || r.Status < 200 || r.Status > 299 {
		return ResultDecision{Kind: "withhold", Message: "the gateway could not check it"}, nil
	}
	var out struct {
		Decision string          `json:"decision"`
		Content  json.RawMessage `json:"content"`
		Message  string          `json:"message"`
		Rules    []string        `json:"rules"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil {
		return ResultDecision{Kind: "withhold", Message: "the gateway's answer could not be read"}, nil
	}
	switch out.Decision {
	case "allow", "redact", "withhold":
		return ResultDecision{Kind: out.Decision, Content: out.Content, Message: out.Message, Rules: out.Rules}, nil
	}
	return ResultDecision{Kind: "withhold", Message: "the gateway's answer was not understood"}, nil
}
