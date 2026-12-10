package tunnel

import (
	"context"
	"testing"
	"time"
)

// One stream that stops reading must not stop the others: frames for every
// stream arrive on one connection read by one loop.
func TestRouteNeverBlocksOnAStreamThatIsNotReading(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slow := &exchange{id: 1, in: make(chan Frame, streamQueue), ctx: ctx, cancel: cancel, win: newWindow(0)}
	s := &session{streams: map[uint32]*exchange{1: slow}}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 3*streamQueue; i++ {
			s.route(Frame{Type: FrameData, StreamID: 1, Payload: []byte("x")})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("route blocked on a full stream")
	}
	if slow.ctx.Err() == nil {
		t.Error("the stream that overran its queue was left running")
	}
}

func TestWindowCreditIsBounded(t *testing.T) {
	w := newWindow(initialWindow)
	w.add(-1 << 40)
	w.add(0)
	if w.n != initialWindow {
		t.Errorf("a non-positive credit changed the window to %d", w.n)
	}
	w.add(1 << 62)
	w.add(1 << 62)
	if w.n > maxWindow || w.n < initialWindow {
		t.Errorf("window = %d, want at most %d", w.n, maxWindow)
	}
}

func TestStreamOverrunReportsWhetherTheRequestWasDispatched(t *testing.T) {
	for name, tc := range map[string]struct {
		handled *ExecError
		want    bool
	}{
		"it had already run":     {nil, true},
		"it reached the target":  {&ExecError{Code: "upstream_reset", Dispatched: true}, true},
		"it never left the host": {&ExecError{Code: "agent_shutdown"}, false},
	} {
		if got := overrunError(tc.handled); got.Dispatched != tc.want || got.Code != "stream_overrun" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestAConnectionNeverHoldsMoreThanTheQueuedByteLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &session{streams: map[uint32]*exchange{}}
	var exs []*exchange
	for id := uint32(1); id <= 8; id++ {
		sctx, scancel := context.WithCancel(ctx)
		ex := &exchange{id: id, s: s, in: make(chan Frame, streamQueue), ctx: sctx, cancel: scancel, win: newWindow(0)}
		s.streams[id] = ex
		exs = append(exs, ex)
	}
	chunk := make([]byte, 256<<10)
	overran := 0
	for i := 0; i < 8*(maxQueuedBytes/len(chunk)); i++ {
		s.route(Frame{Type: FrameData, StreamID: uint32(i%8) + 1, Payload: chunk})
		if s.queuedBytes.Load() > maxQueuedBytes {
			t.Fatalf("the connection holds %d bytes, limit %d", s.queuedBytes.Load(), int64(maxQueuedBytes))
		}
	}
	for _, ex := range exs {
		if ex.overran.Load() {
			overran++
		}
	}
	if overran == 0 {
		t.Error("no stream was ended for holding too much")
	}
	// Ending an exchange gives its queued bytes back.
	for _, ex := range exs {
		ex.drainQueue()
	}
	if got := s.queuedBytes.Load(); got != 0 {
		t.Errorf("%d bytes still counted after every queue was drained", got)
	}
}
