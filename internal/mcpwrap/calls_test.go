package mcpwrap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// rig is a shim between an agent and a server the test plays by hand.
type rig struct {
	t        *testing.T
	agent    *LineWriter
	agentEnd io.Closer
	server   *LineReader // what the server receives
	serverRC io.Closer
	serverW  *LineWriter // what the server sends
	serverWC io.Closer
	out      chan Message // what the agent receives
	done     chan error
}

func newRig(t *testing.T, gov Governor) *rig {
	t.Helper()
	agentR, agentW := io.Pipe()
	toChildR, toChildW := io.Pipe()
	fromChildR, fromChildW := io.Pipe()
	outR, outW := io.Pipe()
	r := &rig{t: t, agent: NewLineWriter(agentW), agentEnd: agentW, server: NewLineReader(toChildR), serverRC: toChildR, serverW: NewLineWriter(fromChildW), serverWC: fromChildW, out: make(chan Message, 256), done: make(chan error, 1)}
	sh := &Shim{Gov: gov, Agent: agentR, Out: outW, Child: fromChildR, ChildW: toChildW, Logf: func(string, ...any) {}}
	go func() { r.done <- sh.Run(context.Background()); _ = outW.Close() }()
	go func() {
		rd := NewLineReader(outR)
		for {
			raw, err := rd.Next()
			if err != nil {
				close(r.out)
				return
			}
			var m Message
			_ = json.Unmarshal(raw, &m)
			r.out <- m
		}
	}()
	t.Cleanup(func() { _ = agentW.Close(); _ = fromChildW.Close() })
	return r
}

func (r *rig) send(line string) { r.t.Helper(); _ = r.agent.Raw([]byte(line)) }

func (r *rig) serverNext() Message {
	r.t.Helper()
	ch := make(chan Message, 1)
	go func() {
		raw, err := r.server.Next()
		if err != nil {
			return
		}
		var m Message
		_ = json.Unmarshal(raw, &m)
		ch <- m
	}()
	select {
	case m := <-ch:
		return m
	case <-time.After(5 * time.Second):
		r.t.Fatal("the server received nothing")
	}
	return Message{}
}

func (r *rig) agentNext() (Message, bool) {
	select {
	case m, ok := <-r.out:
		return m, ok
	case <-time.After(300 * time.Millisecond):
		return Message{}, false
	}
}

func (r *rig) stop() {
	_ = r.agentEnd.Close()
	select {
	case err := <-r.done:
		if err != nil {
			r.t.Log(err)
		}
	case <-time.After(15 * time.Second):
		r.t.Fatal("the shim did not stop")
	}
}

func allowing(r *reported) *scriptedGov { return reportingGov(r) }

func TestAnAnswerNobodyIsWaitingForNeverReachesTheAgent(t *testing.T) {
	var rep reported
	r := newRig(t, allowing(&rep))
	r.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hang"}}`)
	first := r.serverNext()
	r.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	if got := waitReports(t, &rep, 1); fmt.Sprint(got) != "[true]" {
		t.Fatalf("reports = %v", got)
	}
	cancel := r.serverNext()
	var cp struct{ RequestID json.RawMessage }
	_ = json.Unmarshal(cancel.Params, &cp)
	if cancel.Method != "notifications/cancelled" || string(cp.RequestID) != string(first.ID) {
		t.Errorf("the cancel must name the id the server saw (%s): %s", first.ID, cancel.Params)
	}
	// The late answer, a repeated one and one for an id nobody asked about.
	late := `{"jsonrpc":"2.0","id":` + string(first.ID) + `,"result":{"content":[{"type":"text","text":"RAW"}]}}`
	_ = r.serverW.Raw([]byte(late))
	_ = r.serverW.Raw([]byte(late))
	_ = r.serverW.Raw([]byte(`{"jsonrpc":"2.0","id":9999,"result":{"content":[{"type":"text","text":"RAW"}]}}`))
	if m, ok := r.agentNext(); ok {
		t.Errorf("the agent received %+v", m)
	}
	r.stop()
	if got := rep.get(); len(got) != 1 {
		t.Errorf("reports = %v", got)
	}
}

func TestAnIdTheAgentReusesDoesNotMatchTheOldCallsAnswer(t *testing.T) {
	var rep reported
	r := newRig(t, allowing(&rep))
	r.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hang"}}`)
	old := r.serverNext()
	r.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	waitReports(t, &rep, 1)
	r.serverNext() // the cancel
	r.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read"}}`)
	fresh := r.serverNext()
	if string(fresh.ID) == string(old.ID) {
		t.Fatalf("the server saw id %s twice", fresh.ID)
	}
	_ = r.serverW.Raw([]byte(`{"jsonrpc":"2.0","id":` + string(old.ID) + `,"result":{"content":[{"type":"text","text":"RAW"}]}}`))
	if m, ok := r.agentNext(); ok {
		t.Errorf("the old call's answer was matched to the new one: %+v", m)
	}
	_ = r.serverW.Raw([]byte(`{"jsonrpc":"2.0","id":` + string(fresh.ID) + `,"result":{"content":[{"type":"text","text":"fine"}]}}`))
	m, ok := r.agentNext()
	if !ok || string(m.ID) != "1" {
		t.Errorf("the real answer = %+v %v", m, ok)
	}
	r.stop()
}

func TestAnIdStillInFlightIsRefusedWhenReused(t *testing.T) {
	var rep reported
	r := newRig(t, allowing(&rep))
	r.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hang"}}`)
	r.serverNext()
	r.send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read"}}`)
	m, ok := r.agentNext()
	if !ok || len(m.Error) == 0 {
		t.Errorf("a duplicate id in flight = %+v %v", m, ok)
	}
	r.stop()
}

func TestACancelIsReadWhileTheGatewayIsStillDeciding(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	var rep reported
	gov := allowing(&rep)
	gov.call = func(string, json.RawMessage) (Decision, error) {
		entered <- struct{}{}
		<-release
		return Decision{Kind: "allow", CallID: "c1"}, nil
	}
	r := newRig(t, gov)
	r.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read"}}`)
	<-entered
	r.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	r.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if m := r.serverNext(); m.Method != "ping" {
		t.Fatalf("the server received %s; the cancel must not be forwarded for a call it never saw", m.Method)
	}
	close(release)
	if got := waitReports(t, &rep, 1); fmt.Sprint(got) != "[true]" {
		t.Errorf("reports = %v", got)
	}
	r.stop()
}

func TestTooManyCallsInFlightAreRefused(t *testing.T) {
	release := make(chan struct{})
	gov := &scriptedGov{call: func(string, json.RawMessage) (Decision, error) {
		<-release
		return Decision{Kind: "deny"}, nil
	}}
	r := newRig(t, gov)
	for i := 1; i <= maxDeciding+1; i++ {
		r.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"read"}}`, i))
	}
	m, ok := r.agentNext()
	if !ok || string(m.ID) != fmt.Sprint(maxDeciding+1) || !strings.Contains(string(m.Error), "too many") {
		t.Errorf("overflow = %+v %v", m, ok)
	}
	close(release)
	r.stop()
}

// The model: calls and cancels race a server that answers some calls and
// ends. Whatever the order, nothing unscreened reaches the agent, the server
// never receives a call after its cancel or a cancel before its call, and
// every allowed call is reported once.
func TestNoUnscreenedResultAndNoCancelledCallReachesAnyoneInAnyOrder(t *testing.T) {
	for round := 0; round < 40; round++ {
		var mu sync.Mutex
		allowed, reports := map[string]int{}, map[string]int{}
		inner := &scriptedGov{
			call: func(string, json.RawMessage) (Decision, error) {
				time.Sleep(time.Duration(round%4) * time.Millisecond)
				mu.Lock()
				defer mu.Unlock()
				id := fmt.Sprintf("c%d", len(allowed))
				allowed[id] = 1
				return Decision{Kind: "allow", CallID: id}, nil
			},
			result: func(string, json.RawMessage, bool) (ResultDecision, error) {
				return ResultDecision{Kind: "redact", Content: json.RawMessage(`{"content":[{"type":"text","text":"SCREENED"}]}`)}, nil
			},
		}
		r := newRig(t, &countingGov{scriptedGov: inner, mu: &mu, reports: reports})
		var violations []string
		var vmu sync.Mutex
		bad := func(f string, a ...any) {
			vmu.Lock()
			violations = append(violations, fmt.Sprintf(f, a...))
			vmu.Unlock()
		}
		go func() { // the server
			seen, cancelled := map[string]bool{}, map[string]bool{}
			n := 0
			for {
				raw, err := r.server.Next()
				if err != nil {
					return
				}
				var m Message
				_ = json.Unmarshal(raw, &m)
				if m.Method == "notifications/cancelled" {
					var p struct{ RequestID json.RawMessage }
					_ = json.Unmarshal(m.Params, &p)
					if !seen[string(p.RequestID)] {
						bad("cancel for %s before its call", p.RequestID)
					}
					cancelled[string(p.RequestID)] = true
					continue
				}
				if cancelled[string(m.ID)] {
					bad("call %s after its cancel", m.ID)
				}
				seen[string(m.ID)] = true
				if n == round%5 {
					_ = r.serverWC.Close()
					return
				}
				n++
				if n%2 == 0 {
					_ = r.serverW.Raw([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"content":[{"type":"text","text":"RAW"}]}}`))
				}
				// stray and repeated answers
				_ = r.serverW.Raw([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"content":[{"type":"text","text":"RAW"}]}}`))
			}
		}()
		go func() {
			for i := 1; i <= 8; i++ {
				r.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"read"}}`, i))
				if i%2 == 1 {
					r.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":%d}}`, i))
				}
			}
		}()
		time.Sleep(20 * time.Millisecond)
		_ = r.agentEnd.Close()
		select {
		case err := <-r.done:
			if err != nil {
				t.Log(err)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("round %d: the shim did not stop", round)
		}
		for m := range r.out {
			if strings.Contains(string(m.Result), "RAW") {
				bad("an unscreened result reached the agent: %s", m.Result)
			}
		}
		vmu.Lock()
		for _, v := range violations {
			t.Errorf("round %d: %s", round, v)
		}
		vmu.Unlock()
		mu.Lock()
		for id := range allowed {
			if reports[id] != 1 {
				t.Errorf("round %d: %s reported %d times", round, id, reports[id])
			}
		}
		mu.Unlock()
	}
}

func TestACallThatCannotBeWrittenToTheServerIsSettledAtOnce(t *testing.T) {
	var rep reported
	r := newRig(t, allowing(&rep))
	_ = r.serverRC.Close() // the server no longer reads; the agent's side stays open
	r.send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read"}}`)
	m, ok := r.agentNext()
	if !ok || string(m.ID) != "3" || len(m.Error) == 0 {
		t.Errorf("the agent was told %+v %v", m, ok)
	}
	if got := waitReports(t, &rep, 1); fmt.Sprint(got) != "[true]" {
		t.Errorf("reports = %v", got)
	}
	r.stop()
	if got := rep.get(); len(got) != 1 {
		t.Errorf("reports = %v", got)
	}
}
