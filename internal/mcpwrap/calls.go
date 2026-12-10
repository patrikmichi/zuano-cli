package mcpwrap

import (
	"context"
	"encoding/json"
	"time"
)

type callEvent int

const (
	// evBegin registers a call before the gateway is asked about it.
	evBegin callEvent = iota
	// evDenied: the gateway refused, held or failed to decide; nothing is owed.
	evDenied
	// evAllowed: the gateway allowed the call; true means go ahead and send it.
	evAllowed
	// evAbandon: an allowed call will not be carried out after all.
	evAbandon
	// evCancel: the agent gave up on the call.
	evCancel
	// evSettled: the result has been checked; nothing is owed.
	evSettled
	// evReported: the failure has been reported; nothing is owed.
	evReported
	// evShutdown: no more calls are taken, and every allowed one is reported.
	evShutdown
)

type callAction int

const (
	actProceed callAction = iota
	// actDrop: the answer belongs to a call that was settled as failed.
	actDrop
	// actUnknown: nothing is waiting on that id.
	actUnknown
)

// step is the only place a tools/call changes state, and it does so under one
// lock: so a call is reported failed if and only if the gateway allowed it and
// the server never answered, and exactly once. The report is part of the
// transition to failing, and the call stays counted in open until that report
// is made. It returns whether the caller may go on (for evBegin and evAllowed).
func (s *Shim) step(id json.RawMessage, ev callEvent, in pending) bool {
	key := string(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	e, present := s.pending[key]
	switch ev {
	case evBegin:
		if s.closing {
			return false
		}
		in.state = deciding
		s.pending[key] = in
		s.open++
		return true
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
		e.state = sent
		s.pending[key] = e
		return true
	case evAbandon, evCancel:
		if !present || e.method != "tools/call" {
			return false
		}
		switch e.state {
		case deciding:
			if ev == evCancel {
				e.cancelled = true
				s.pending[key] = e
			}
		case sent:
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
			case e.state == sent:
				s.fail(k, e)
			}
		}
	}
	return false
}

// answer is the server's answer to a tools/call; the call is moved on to
// being checked, unless it was already settled.
func (s *Shim) answer(id json.RawMessage) (pending, callAction) {
	key := string(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.pending[key]
	switch {
	case !ok:
		return pending{}, actUnknown
	case e.state != sent:
		return pending{}, actDrop
	}
	e.state = answering
	s.pending[key] = e
	return e, actProceed
}

func (s *Shim) remove(key string) {
	delete(s.pending, key)
	s.open--
	s.cond.Broadcast()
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

// cancelled settles the call an agent gave up on.
func (s *Shim) cancelled(m Message) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(m.Params, &p) == nil && len(p.RequestID) > 0 {
		s.step(p.RequestID, evCancel, pending{})
	}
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
