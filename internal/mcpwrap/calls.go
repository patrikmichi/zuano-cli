package mcpwrap

import (
	"context"
	"encoding/json"
	"strconv"
	"time"
)

type callEvent int

const (
	// evDenied: the gateway refused, held or failed to decide; nothing is owed.
	evDenied callEvent = iota
	// evAllowed: the gateway allowed the call; true means go ahead and write it.
	evAllowed
	// evSent: the call has been written to the server.
	evSent
	// evAbandon: an allowed call will not be carried out after all.
	evAbandon
	// evSettled: the result has been checked; nothing is owed.
	evSettled
	// evReported: the failure has been reported; nothing is owed.
	evReported
	// evShutdown: no more calls are taken, and every allowed one is reported.
	evShutdown
)

// register takes a request in under a new id of the shim's own, which is the
// only id the server ever sees. why is set when it is refused: the shim is
// stopping, or the agent's id is still in flight.
func (s *Shim) register(in pending) (internal json.RawMessage, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	agent := string(in.agentID)
	switch {
	case s.closing:
		return nil, "the server has stopped"
	case s.byAgent[agent] != "":
		return nil, "that request id is already in use"
	}
	s.nextID++
	key := strconv.FormatInt(s.nextID, 10)
	s.pending[key], s.byAgent[agent] = in, key
	if in.method == "tools/call" {
		s.open++
	}
	return json.RawMessage(key), ""
}

// step is the only place a tools/call changes state, and it does so under one
// lock: so a call is reported failed if and only if the gateway allowed it and
// the server never answered, and exactly once. The report is part of the
// transition to failing, and the call stays counted in open until that report
// is made. For evAllowed it returns whether to write the call; for evSent
// whether the agent cancelled it meanwhile, so the server must be told.
func (s *Shim) step(id json.RawMessage, ev callEvent, in pending) bool {
	key := string(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	e, present := s.pending[key]
	switch ev {
	case evDenied:
		if present && e.state == deciding {
			s.remove(key)
		}
	case evAllowed:
		if !present || e.state != deciding {
			return false
		}
		e.call = in.call
		if e.cancelled || s.closing {
			s.fail(key, e)
			return false
		}
		e.state = sending
		s.pending[key] = e
		return true
	case evSent:
		if !present || e.state != sending {
			return false
		}
		if e.cancelled || s.closing {
			s.fail(key, e)
			return e.cancelled
		}
		e.state = sent
		s.pending[key] = e
	case evAbandon:
		if present && (e.state == sending || e.state == sent) {
			s.fail(key, e)
		}
	case evSettled, evReported:
		if present {
			s.remove(key)
		}
	case evShutdown:
		s.closing = true
		for k, e := range s.pending {
			switch {
			case e.method != "tools/call":
				delete(s.pending, k)
				delete(s.byAgent, string(e.agentID))
			case e.state == sent:
				s.fail(k, e)
			}
		}
	}
	return false
}

type callAction int

const (
	actProceed callAction = iota
	// actDrop: nothing is waiting for this answer.
	actDrop
)

// answer is the server's answer, under the shim's id. The request it belongs
// to moves on to being checked (a tool call) or is done (anything else); an
// answer for a call already settled, or for an id nobody was given, is dropped.
func (s *Shim) answer(id json.RawMessage) (pending, callAction) {
	key := string(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.pending[key]
	switch {
	case !ok:
		return pending{}, actDrop
	case e.method != "tools/call":
		s.remove(key)
		return e, actProceed
	case e.state == sending && e.cancelled:
		s.fail(key, e)
		return pending{}, actDrop
	case e.state != sending && e.state != sent:
		return pending{}, actDrop
	}
	e.state = answering
	s.pending[key] = e
	return e, actProceed
}

// remove drops a settled request. Called with mu held.
func (s *Shim) remove(key string) {
	if e, ok := s.pending[key]; ok {
		delete(s.pending, key)
		delete(s.byAgent, string(e.agentID))
		if e.method == "tools/call" {
			s.open--
		}
		s.cond.Broadcast()
	}
}

// fail moves a call to failing and starts its report. Called with mu held.
func (s *Shim) fail(key string, e pending) {
	e.state = failing
	s.pending[key] = e
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), reportWait)
		defer cancel()
		if _, err := s.Gov.Result(ctx, e.call, e.tool, json.RawMessage(`{"isError":true,"content":[]}`), true); err != nil {
			s.logf("the failure of %s could not be reported: %v", e.tool, err)
		}
		s.step(json.RawMessage(key), evReported, pending{})
	}()
}

// cancelled settles the call an agent gave up on, then tells the server, with
// the id the server knows it by. A call the server was never given is not
// mentioned to it.
func (s *Shim) cancelled(m Message) error {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
		Reason    json.RawMessage `json:"reason"`
	}
	if json.Unmarshal(m.Params, &p) != nil || len(p.RequestID) == 0 {
		return nil
	}
	s.mu.Lock()
	key := s.byAgent[string(p.RequestID)]
	e, ok := s.pending[key]
	forward := false
	if ok {
		forward = true
		if e.method == "tools/call" {
			switch e.state {
			case deciding, sending:
				e.cancelled, forward = true, false
				s.pending[key] = e
			case sent:
				s.fail(key, e)
			default:
				forward = false
			}
		}
	}
	s.mu.Unlock()
	if !forward {
		return nil
	}
	n := cancelNotice(json.RawMessage(key))
	if len(p.Reason) > 0 {
		n.Params = mustJSON(map[string]any{"requestId": json.RawMessage(key), "reason": p.Reason})
	}
	return s.toChild.JSON(n)
}

// shutdown ends a run: no call is taken any more, every allowed call that the
// server has not answered is reported as failed (so its approval is settled by
// that report and not left claimed), and it waits, bounded, until every call is
// settled.
func (s *Shim) shutdown() {
	s.step(nil, evShutdown, pending{})
	expired := false
	t := time.AfterFunc(settleWait, func() {
		s.mu.Lock()
		expired = true
		s.cond.Broadcast()
		s.mu.Unlock()
	})
	defer t.Stop()
	s.mu.Lock()
	for s.open > 0 && !expired {
		s.cond.Wait()
	}
	s.mu.Unlock()
}
