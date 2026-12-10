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
	slow := &exchange{id: 1, in: make(chan Frame, 2), ctx: ctx, cancel: cancel, win: newWindow(0)}
	s := &session{streams: map[uint32]*exchange{1: slow}}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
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
