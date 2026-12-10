package mcpwrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// Decision is a governor's answer for a tool call.
type Decision struct {
	// Kind is allow, deny, pending or redact.
	Kind       string
	CallID     string
	Reason     string
	Message    string
	ApprovalID string
	URL        string
	// Arguments replace the call's when Kind is redact.
	Arguments json.RawMessage
	// Rules names the data rules that rewrote the arguments, when the gateway
	// says which.
	Rules []string
}

// ResultDecision is a governor's answer for a tool result.
type ResultDecision struct {
	// Kind is allow, redact or withhold.
	Kind    string
	Content json.RawMessage
	Message string
	// Rules names the data rules that rewrote the result, when the gateway
	// says which.
	Rules []string
}

// Governor decides what the shim serves and relays.
type Governor interface {
	// Start prepares the governor; an error ends the shim before it relays
	// anything.
	Start(ctx context.Context) error
	// Tools returns the definitions to serve for one page of the server's
	// list; final is set on the last page.
	Tools(ctx context.Context, live []Definition, final bool) ([]Definition, error)
	Call(ctx context.Context, tool string, args json.RawMessage) (Decision, error)
	Result(ctx context.Context, d Decision, tool string, result json.RawMessage, isErr bool) (ResultDecision, error)
	Close()
}

// Shim relays MCP between an agent and a server it governs.
type Shim struct {
	Gov    Governor
	Agent  io.Reader
	Out    io.Writer
	Child  io.Reader // the server's stdout
	ChildW io.Writer // the server's stdin
	Logf   func(format string, args ...any)

	toAgent, toChild *LineWriter
	mu               sync.Mutex
	pending          map[string]pending
	seen             map[string]bool
}

type pending struct {
	method string
	tool   string
	call   Decision
	// settled is a call whose outcome has been reported (the agent cancelled
	// it); the server's late answer is dropped.
	settled bool
}

func (s *Shim) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Shim) take(id json.RawMessage) (pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[string(id)]
	delete(s.pending, string(id))
	return p, ok
}

func (s *Shim) put(id json.RawMessage, p pending) {
	s.mu.Lock()
	s.pending[string(id)] = p
	s.mu.Unlock()
}

// Run relays until the agent or the server closes its side.
func (s *Shim) Run(ctx context.Context) error {
	s.toAgent, s.toChild = NewLineWriter(s.Out), NewLineWriter(s.ChildW)
	s.pending, s.seen = map[string]pending{}, map[string]bool{}
	if err := s.Gov.Start(ctx); err != nil {
		return err
	}
	defer s.Gov.Close()
	errs := make(chan error, 2)
	go func() { errs <- s.fromAgent(ctx) }()
	go func() { errs <- s.fromChild(ctx) }()
	err := <-errs
	if closer, ok := s.ChildW.(io.Closer); ok {
		_ = closer.Close()
	}
	s.settleOutstanding(ctx)
	return err
}

// settleOutstanding reports every call the gateway allowed and that never got
// an answer (the server died, or the agent left) as failed, so its approval is
// settled by this report and not left claimed.
func (s *Shim) settleOutstanding(ctx context.Context) {
	s.mu.Lock()
	var open []pending
	for id, p := range s.pending {
		if p.method == "tools/call" && !p.settled {
			open = append(open, p)
		}
		delete(s.pending, id)
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, p := range open {
		s.reportFailure(ctx, p)
	}
}

func (s *Shim) reportFailure(ctx context.Context, p pending) {
	if _, err := s.Gov.Result(ctx, p.call, p.tool, json.RawMessage(`{"isError":true,"content":[]}`), true); err != nil {
		s.logf("the failure of %s could not be reported: %v", p.tool, err)
	}
}

// cancelled settles the call an agent gave up on. It is reported once; what
// the server answers later is dropped.
func (s *Shim) cancelled(ctx context.Context, m Message) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(m.Params, &p) != nil || len(p.RequestID) == 0 {
		return
	}
	s.mu.Lock()
	call, ok := s.pending[string(p.RequestID)]
	if ok && call.method == "tools/call" && !call.settled {
		call.settled = true
		s.pending[string(p.RequestID)] = call
	} else {
		ok = false
	}
	s.mu.Unlock()
	if ok {
		s.reportFailure(ctx, call)
	}
}

func (s *Shim) fromAgent(ctx context.Context) error {
	r := NewLineReader(s.Agent)
	for {
		raw, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		m, checked, ok := parseChecked(raw)
		if !ok {
			if !json.Valid(raw) {
				continue
			}
			// What cannot be read one way is not acted on; the sender is told.
			if err := s.toAgent.JSON(Message{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: mustJSON(map[string]any{"code": -32600, "message": "the message is not valid, or can be read in more than one way"})}); err != nil {
				return err
			}
			continue
		}
		raw = checked
		if !m.IsRequest() {
			if m.Method == "notifications/cancelled" {
				s.cancelled(ctx, m)
			}
			if err := s.toChild.Raw(raw); err != nil {
				return err
			}
			continue
		}
		if err := s.agentRequest(ctx, m, raw); err != nil {
			return err
		}
	}
}

func (s *Shim) agentRequest(ctx context.Context, m Message, raw []byte) error {
	switch m.Method {
	case "initialize":
		s.put(m.ID, pending{method: m.Method})
		return s.toChild.Raw(dropClientCapabilities(m, raw))
	case "tools/list":
		s.put(m.ID, pending{method: m.Method})
		return s.toChild.Raw(raw)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.Name == "" {
			return s.toAgent.JSON(errorResponse(m.ID, -32602, "tools/call needs a tool name"))
		}
		d, err := s.Gov.Call(ctx, p.Name, p.Arguments)
		if err != nil {
			s.logf("the governor failed on %s: %v", p.Name, err)
			return s.toAgent.JSON(toolResult(m.ID, true, "The call was not made: the firewall could not decide ("+err.Error()+").", nil))
		}
		switch d.Kind {
		case "allow":
			s.put(m.ID, pending{method: m.Method, tool: p.Name, call: d})
			return s.toChild.Raw(raw)
		case "redact":
			// The call runs with the arguments the gateway rewrote, or not at all.
			if !isObject(d.Arguments) {
				return s.toAgent.JSON(toolResult(m.ID, true, "The call was not made: the firewall asked for its arguments to be changed but did not send usable changed arguments.", map[string]any{"reason": "invalid_arguments"}))
			}
			s.logf("the firewall cleaned the arguments of %s (%s)", p.Name, cleanedSummary(d.Rules, changedFields(p.Arguments, d.Arguments)))
			s.put(m.ID, pending{method: m.Method, tool: p.Name, call: d})
			return s.toChild.JSON(Message{JSONRPC: "2.0", ID: m.ID, Method: m.Method, Params: mustJSON(map[string]any{"name": p.Name, "arguments": d.Arguments})})
		case "pending":
			text := "This call needs approval. " + d.Message
			return s.toAgent.JSON(toolResult(m.ID, true, text, map[string]any{"status": "pending_approval", "approval_id": d.ApprovalID, "url": d.URL}))
		default:
			text := "The firewall refused this call"
			if d.Reason != "" {
				text += " (" + d.Reason + ")"
			}
			if d.Message != "" {
				text += ": " + d.Message
			}
			return s.toAgent.JSON(toolResult(m.ID, true, text, map[string]any{"reason": d.Reason}))
		}
	}
	return s.toChild.Raw(raw)
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// dropClientCapabilities removes what lets the server ask the agent for
// anything: sampling, elicitation and roots.
func dropClientCapabilities(m Message, raw []byte) []byte {
	var params map[string]json.RawMessage
	if json.Unmarshal(m.Params, &params) != nil {
		return raw
	}
	var caps map[string]json.RawMessage
	if json.Unmarshal(params["capabilities"], &caps) != nil {
		return raw
	}
	for _, k := range []string{"sampling", "elicitation", "roots"} {
		delete(caps, k)
	}
	params["capabilities"] = mustJSON(caps)
	m.Params = mustJSON(params)
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

func (s *Shim) fromChild(ctx context.Context) error {
	r := NewLineReader(s.Child)
	for {
		raw, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		m, checked, ok := parseChecked(raw)
		raw = checked
		switch {
		case !ok:
			s.logf("a message from the server was dropped: it is not valid, or can be read in more than one way")
			continue
		case m.IsRequest():
			// The server asking the agent for something: refused.
			if err := s.toChild.JSON(errorResponse(m.ID, -32601, "not available through the firewall")); err != nil {
				return err
			}
		case m.IsResponse():
			if err := s.childResponse(ctx, m, raw); err != nil {
				return err
			}
		default:
			if err := s.toAgent.Raw(raw); err != nil {
				return err
			}
		}
	}
}

func (s *Shim) childResponse(ctx context.Context, m Message, raw []byte) error {
	p, ok := s.take(m.ID)
	if !ok {
		return s.toAgent.Raw(raw)
	}
	switch p.method {
	case "tools/list":
		return s.toolsListResponse(ctx, m, raw)
	case "tools/call":
		if p.settled {
			return nil
		}
		isErr := len(m.Error) > 0 || resultFailed(m.Result)
		body := m.Result
		if len(m.Error) > 0 {
			body = m.Error
		}
		rd, err := s.Gov.Result(ctx, p.call, p.tool, body, isErr)
		if err != nil {
			s.logf("the governor failed on the result of %s: %v", p.tool, err)
			return s.toAgent.JSON(toolResult(m.ID, true, "The result was withheld: the firewall could not check it ("+err.Error()+").", nil))
		}
		switch rd.Kind {
		case "redact":
			s.logf("the firewall cleaned the result of %s (%s)", p.tool, cleanedSummary(rd.Rules, nil))
			m.Result = rd.Content
			return s.toAgent.JSON(m)
		case "withhold":
			text := "The result was withheld by the firewall"
			if rd.Message != "" {
				text += ": " + rd.Message
			}
			return s.toAgent.JSON(toolResult(m.ID, true, text, nil))
		}
	}
	return s.toAgent.Raw(raw)
}

func (s *Shim) toolsListResponse(ctx context.Context, m Message, raw []byte) error {
	if len(m.Error) > 0 {
		return s.toAgent.Raw(raw)
	}
	defs, rest, err := decodeDefinitions(m.Result)
	if err != nil {
		return s.toAgent.JSON(errorResponse(m.ID, -32603, fmt.Sprintf("the server's tool list could not be read: %v", err)))
	}
	final := len(rest["nextCursor"]) == 0 || string(rest["nextCursor"]) == "null"
	served, err := s.Gov.Tools(ctx, defs, final)
	if err != nil {
		return s.toAgent.JSON(errorResponse(m.ID, -32603, fmt.Sprintf("the firewall could not check the tool list: %v", err)))
	}
	if served == nil {
		served = []Definition{}
	}
	rest["tools"] = mustJSON(served)
	m.Result = mustJSON(rest)
	return s.toAgent.JSON(m)
}

// resultFailed is a tool result that says the tool failed.
func resultFailed(result json.RawMessage) bool {
	var r struct {
		IsError bool `json:"isError"`
	}
	return json.Unmarshal(result, &r) == nil && r.IsError
}

func isObject(raw json.RawMessage) bool {
	var obj map[string]json.RawMessage
	return json.Unmarshal(raw, &obj) == nil && obj != nil
}

// changedFields lists where two argument objects differ, by name and never by
// value.
func changedFields(before, after json.RawMessage) []string {
	var a, b any
	if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil {
		return nil
	}
	var out []string
	var walk func(x, y any, path string)
	walk = func(x, y any, path string) {
		xm, xok := x.(map[string]any)
		ym, yok := y.(map[string]any)
		if !xok || !yok {
			if !reflect.DeepEqual(x, y) {
				out = append(out, path)
			}
			return
		}
		keys := map[string]bool{}
		for k := range xm {
			keys[k] = true
		}
		for k := range ym {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			child := k
			if path != "" {
				child = path + "." + k
			}
			walk(xm[k], ym[k], child)
		}
	}
	walk(a, b, "")
	return out
}

const maxNamed = 10

// cleanedSummary names the rules and fields a rewrite touched; it holds no
// values.
func cleanedSummary(rules, fields []string) string {
	named := func(label string, names []string) string {
		shown := make([]string, 0, maxNamed+1)
		for i, n := range names {
			if i == maxNamed {
				shown = append(shown, "...")
				break
			}
			shown = append(shown, textsafe.Clean(n))
		}
		return label + ": " + strings.Join(shown, ", ")
	}
	parts := []string{"rules not reported"}
	if len(rules) > 0 {
		parts = []string{named("rules", rules)}
	}
	if len(fields) > 0 {
		parts = append(parts, named("fields", fields))
	}
	return strings.Join(parts, "; ")
}
