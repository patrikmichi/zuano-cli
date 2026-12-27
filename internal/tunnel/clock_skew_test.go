package tunnel

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func issued(at time.Time) RequestHeader {
	return baseHeader(RequestHeader{Target: "erp", IssuedAtMs: at.UnixMilli()})
}

func serverTimeAt(t time.Time) json.RawMessage {
	return json.RawMessage(strconv.FormatInt(t.UnixMilli(), 10))
}

// The broker is not trusted: its clock is taken only when it is close to the
// agent's own.
func TestTheBrokersClockIsTakenOnlyWhenItIsCloseToTheAgents(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		at   time.Time
		want bool
	}{
		"in step":       {now, true},
		"ahead 20 s":    {now.Add(20 * time.Second), true},
		"behind 25 s":   {now.Add(-25 * time.Second), true},
		"ahead 45 s":    {now.Add(45 * time.Second), false},
		"behind 45 s":   {now.Add(-45 * time.Second), false},
		"an hour back":  {now.Add(-time.Hour), false},
		"ten min ahead": {now.Add(10 * time.Minute), false},
	} {
		off, err := acceptServerOffset(serverTimeAt(tc.at), now)
		var skew *ClockSkewError
		if tc.want && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !tc.want && (!errors.As(err, &skew) || off != 0 || !strings.Contains(err.Error(), "clock")) {
			t.Errorf("%s: offset %s, err %v", name, off, err)
		}
	}
	if off, err := acceptServerOffset(json.RawMessage(`null`), now); err != nil || off != 0 {
		t.Errorf("no server time: %s, %v", off, err)
	}
}

func TestGuardRefusesAnOffsetBeyondTheLimitAndKeepsTheLast(t *testing.T) {
	g := NewGuard("org_1", "net_1")
	if err := g.SetOffset(20 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := g.SetOffset(10 * time.Minute); err == nil {
		t.Fatal("an offset of ten minutes was taken")
	}
	now := time.Now()
	if err := g.Check(issued(now.Add(20*time.Second)), now); err != nil {
		t.Errorf("the 20 s offset was lost: %v", err)
	}
}

// The audit's replay: a request the agent ran is stored by the broker and
// presented again after the replay memory has expired, with the broker's clock
// set to the request's own time.
func TestAReplayAfterTheMemoryExpiredIsRefusedWhateverTheBrokerSays(t *testing.T) {
	t0 := time.Now()
	g := NewGuard("org_1", "net_1")
	h := issued(t0)
	if err := g.Check(h, t0); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(10 * time.Minute)
	// The broker reports a clock that makes the old request look current.
	if off, err := acceptServerOffset(serverTimeAt(t0.Add(2*time.Second)), later); err == nil {
		_ = g.SetOffset(off)
	}
	if err := g.Check(h, later); !errors.Is(err, ErrExpired) {
		t.Errorf("the replay after ten minutes: %v", err)
	}
	// Even the largest offset the agent takes does not reach back that far.
	_ = g.SetOffset(-maxClockSkew)
	if err := g.Check(h, later); !errors.Is(err, ErrExpired) {
		t.Errorf("the replay with the largest offset: %v", err)
	}
}

func TestReplayMemoryCoversTheWindowAndTheLargestSkew(t *testing.T) {
	g := NewGuard("org_1", "net_1")
	g.Memory = time.Second // a mistaken setting
	t0 := time.Now()
	h := issued(t0)
	if err := g.Check(h, t0); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(h, t0.Add(g.Window+maxClockSkew-time.Second)); !errors.Is(err, ErrReplay) && !errors.Is(err, ErrExpired) {
		t.Errorf("a request still inside the widest freshness window was accepted again: %v", err)
	}
}

func TestAgentClockSetBackwardsDoesNotReopenOldRequests(t *testing.T) {
	t0 := time.Now()
	g := NewGuard("org_1", "net_1")
	if err := g.Check(issued(t0), t0); err != nil {
		t.Fatal(err)
	}
	// Ten minutes on, the memory has expired and the clock is put back to where it was.
	if err := g.Check(issued(t0.Add(10*time.Minute)), t0.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	old := issued(t0.Add(time.Second))
	if err := g.Check(old, t0.Add(2*time.Second)); !errors.Is(err, ErrExpired) {
		t.Errorf("an old request after the clock went back: %v", err)
	}
}

func TestARestartKeepsWhatWasAcceptedBefore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "replay.json")
	t0 := time.Now()
	g := NewGuard("org_1", "net_1")
	if err := g.LoadHighWater(path, t0); err != nil {
		t.Fatal(err)
	}
	first := issued(t0)
	if err := g.Check(first, t0); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(10 * time.Minute)
	if err := g.Check(issued(later), later); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v", err)
	}

	// A new process whose clock was put back to the time of the first request:
	// that request looks current and the memory that held its nonce is gone.
	g2 := NewGuard("org_1", "net_1")
	back := t0.Add(time.Second)
	g2.SetStart(back)
	if err := g2.LoadHighWater(path, back); err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := g2.Check(first, back); !errors.Is(err, ErrExpired) {
		t.Errorf("the replay after a restart with the clock back: %v", err)
	}

	// With the right clock, what was accepted stays refused and new requests pass.
	restarted := later.Add(10 * time.Second)
	g3 := NewGuard("org_1", "net_1")
	if err := g3.LoadHighWater(path, restarted); err != nil {
		t.Fatal(err)
	}
	if err := g3.Check(issued(later), restarted); !errors.Is(err, ErrExpired) {
		t.Errorf("a request issued at the last accepted time: %v", err)
	}
	if err := g3.Check(issued(restarted), restarted); err != nil {
		t.Errorf("a new request after a restart: %v", err)
	}
}

func TestALostOrCorruptHighWaterFileIsHandledSafely(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Now()
	missing := NewGuard("org_1", "net_1")
	if err := missing.LoadHighWater(filepath.Join(dir, "none.json"), t0); err != nil {
		t.Errorf("a first start is not an error: %v", err)
	}
	for name, content := range map[string]string{
		"garbage":     "not json",
		"empty":       "",
		"far future":  `{"v":1,"high_water_ms":` + strconv.FormatInt(t0.Add(3*366*24*time.Hour).UnixMilli(), 10) + `}`,
		"wrong shape": `{"v":2,"high_water_ms":"x"}`,
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		g := NewGuard("org_1", "net_1")
		g.SetStart(t0)
		if err := g.LoadHighWater(path, t0); err == nil {
			t.Errorf("%s: the bad file was not reported", name)
		}
		// The agent still runs: the floor is its own start, as with no file.
		if err := g.Check(issued(t0.Add(time.Second)), t0.Add(time.Second)); err != nil {
			t.Errorf("%s: a fresh request was refused: %v", name, err)
		}
		if err := g.Check(issued(t0.Add(-30*time.Second)), t0.Add(time.Second)); !errors.Is(err, ErrExpired) {
			t.Errorf("%s: a request from before the start was accepted: %v", name, err)
		}
	}
}

func TestAgentsOnOneNetworkKeepTheirOwnState(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Now()
	a, b := NewGuard("org_1", "net_1"), NewGuard("org_1", "net_1")
	if err := a.LoadHighWater(filepath.Join(dir, "a.json"), t0); err != nil {
		t.Fatal(err)
	}
	if err := b.LoadHighWater(filepath.Join(dir, "b.json"), t0); err != nil {
		t.Fatal(err)
	}
	if err := a.Check(issued(t0), t0); err != nil {
		t.Fatal(err)
	}
	b2 := NewGuard("org_1", "net_1")
	if err := b2.LoadHighWater(filepath.Join(dir, "b.json"), t0); err != nil {
		t.Fatal(err)
	}
	if err := b2.Check(issued(t0), t0); err != nil {
		t.Errorf("one agent's accepted request blocked another agent: %v", err)
	}
}

func TestAnAgentStateFileNameFollowsTheAgentID(t *testing.T) {
	if replayStatePath("/s", "nag_1") == replayStatePath("/s", "nag_2") || !strings.HasPrefix(replayStatePath("/s", "nag_1"), "/s/") {
		t.Error("two agents share a state file")
	}
}

func TestRequestsMayArriveOutOfOrderInsideTheWindow(t *testing.T) {
	g := NewGuard("org_1", "net_1")
	t0 := time.Now()
	newer, older := issued(t0), issued(t0.Add(-30*time.Second))
	if err := g.Check(newer, t0); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(older, t0); err != nil {
		t.Errorf("a valid request 30 s older than another was refused: %v", err)
	}
	if err := g.Check(older, t0); !errors.Is(err, ErrReplay) {
		t.Errorf("the same request again: %v", err)
	}
}

func TestReplayMemoryRefusesInsteadOfForgetting(t *testing.T) {
	g := NewGuard("org_1", "net_1")
	t0 := time.Now()
	first := issued(t0)
	if err := g.Check(first, t0); err != nil {
		t.Fatal(err)
	}
	for i := 0; len(g.seen) < maxRemembered; i++ {
		g.seen["x:"+strconv.Itoa(i)] = t0
	}
	if err := g.Check(issued(t0), t0); !errors.Is(err, ErrOverloaded) {
		t.Errorf("a full memory: %v", err)
	}
	if err := g.Check(first, t0); !errors.Is(err, ErrReplay) {
		t.Errorf("a remembered request after the memory filled: %v", err)
	}
	if e := cryptoError(ErrOverloaded); e.Code != "agent_busy" || !e.Retryable {
		t.Errorf("%+v", e)
	}
}
