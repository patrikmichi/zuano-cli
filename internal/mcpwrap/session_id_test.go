package mcpwrap

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type apiRoutes = map[string]func(map[string]any) (int, any)

func sessionWithID(id string, status string, pins ...sessionPin) map[string]any {
	doc := sessionDoc(status, pins...)
	if id != "" {
		doc["sessionId"] = id
	}
	return doc
}

// The session id binds changes, calls and snapshots to the package the machine
// started with.
func TestSessionIDIsSentOnChangesCallsAndSnapshotsAndPackageSpecOnChanges(t *testing.T) {
	read := def("read", "Reads")
	api := &fakeAPI{routes: apiRoutes{
		"POST /api/fw/local/session": func(map[string]any) (int, any) {
			doc := sessionWithID("fws_1", "active", pinFor(read, "read"))
			doc["settings"].(map[string]any)["fastReads"] = true
			return 200, doc
		},
		"POST /api/fw/local/changes":  func(map[string]any) (int, any) { return 200, map[string]any{} },
		"POST /api/fw/local/calls":    func(map[string]any) (int, any) { return 200, map[string]any{"decision": "allow", "callId": "c1"} },
		"POST /api/fw/local/snapshot": func(map[string]any) (int, any) { return 403, map[string]any{"error": "fast_reads_disabled"} },
	}}
	g := newOnline(api)
	g.Screen = "gateway"
	ctx := context.Background()
	if err := g.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if _, err := g.Tools(ctx, []Definition{read, def("extra", "New")}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Call(ctx, "read", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"changes", "calls", "snapshot"} {
		bodies := api.bodies["POST /api/fw/local/"+path]
		if len(bodies) == 0 || bodies[0]["sessionId"] != "fws_1" {
			t.Errorf("%s: %v", path, bodies)
		}
	}
	if b := api.bodies["POST /api/fw/local/changes"][0]; b["packageSpec"] != "@acme/files" {
		t.Errorf("changes lack the package: %v", b)
	}
}

func TestAGatewayWithoutSessionIDWorksAsBefore(t *testing.T) {
	read := def("read", "Reads")
	api := &fakeAPI{routes: apiRoutes{
		"POST /api/fw/local/session": func(map[string]any) (int, any) { return 200, sessionWithID("", "active", pinFor(read, "read")) },
		"POST /api/fw/local/changes": func(map[string]any) (int, any) { return 200, map[string]any{} },
		"POST /api/fw/local/calls":   func(map[string]any) (int, any) { return 200, map[string]any{"decision": "allow", "callId": "c1"} },
	}}
	g := newOnline(api)
	ctx := context.Background()
	if err := g.Start(ctx); err != nil {
		t.Fatal(err)
	}
	_, _ = g.Tools(ctx, []Definition{read, def("extra", "New")}, true)
	d, err := g.Call(ctx, "read", json.RawMessage(`{}`))
	if err != nil || d.Kind != "allow" {
		t.Fatalf("%+v %v", d, err)
	}
	for _, path := range []string{"changes", "calls"} {
		if _, has := api.bodies["POST /api/fw/local/"+path][0]["sessionId"]; has {
			t.Errorf("%s carries a session id the gateway never gave", path)
		}
	}
}

func conflict(code string) (int, any) {
	return 409, map[string]any{"error": code, "message": "This server now starts another package; start a new session."}
}

func TestPackageChangedOnChangesOpensANewSessionOnceAndReportsTheToolsAgain(t *testing.T) {
	read, extra := def("read", "Reads"), def("extra", "New")
	var sessions, changes atomic.Int32
	api := &fakeAPI{routes: apiRoutes{
		"POST /api/fw/local/session": func(map[string]any) (int, any) {
			n := sessions.Add(1)
			if n == 1 {
				return 200, sessionWithID("fws_old", "active", pinFor(read, "read"))
			}
			return 200, sessionWithID("fws_new", "pending")
		},
		"POST /api/fw/local/changes": func(b map[string]any) (int, any) {
			if changes.Add(1) == 1 || b["sessionId"] != "fws_new" {
				return conflict("package_changed")
			}
			return 200, map[string]any{}
		},
	}}
	g := newOnline(api)
	ctx := context.Background()
	if err := g.Start(ctx); err != nil {
		t.Fatal(err)
	}
	served, err := g.Tools(ctx, []Definition{read, extra}, true)
	if err != nil || len(served) != 0 {
		t.Errorf("served %v, %v: nothing of the old package's pins may be served", served, err)
	}
	if sessions.Load() != 2 || changes.Load() != 2 {
		t.Fatalf("%d sessions, %d change reports", sessions.Load(), changes.Load())
	}
	// Both tools are reported again, as additions against the new session.
	second := api.bodies["POST /api/fw/local/changes"][1]
	if got := len(second["changes"].([]any)); got != 2 || second["sessionId"] != "fws_new" {
		t.Errorf("second report: %v", second)
	}
}

func TestPackageChangedTwiceSaysPlainlyAnAdministratorMustApprove(t *testing.T) {
	read := def("read", "Reads")
	var logs []string
	api := &fakeAPI{routes: apiRoutes{
		"POST /api/fw/local/session": func(map[string]any) (int, any) { return 200, sessionWithID("fws_x", "active", pinFor(read, "read")) },
		"POST /api/fw/local/changes": func(map[string]any) (int, any) { return conflict("package_changed") },
		"POST /api/fw/local/calls":   func(map[string]any) (int, any) { return conflict("package_changed") },
	}}
	g := newOnline(api)
	g.Logf = func(f string, a ...any) { logs = append(logs, strings.TrimSpace(f)) }
	ctx := context.Background()
	if err := g.Start(ctx); err != nil {
		t.Fatal(err)
	}
	_, _ = g.Tools(ctx, []Definition{read, def("extra", "New")}, true)
	if n := len(api.bodies["POST /api/fw/local/session"]); n != 2 {
		t.Errorf("the session was opened %d times, want the first and one more", n)
	}
	d, err := g.Call(ctx, "read", json.RawMessage(`{}`))
	if err != nil || d.Kind != "deny" || d.Reason != "package_changed" || !strings.Contains(d.Message, "administrator") || !strings.Contains(d.Message, "program") {
		t.Errorf("%+v %v", d, err)
	}
	if n := len(api.bodies["POST /api/fw/local/session"]); n != 3 {
		t.Errorf("a call reopened the session %d times in all, want one more", n)
	}
}

func TestACallAfterPackageChangeIsRetriedOnceOnTheNewSession(t *testing.T) {
	read := def("read", "Reads")
	var sessions atomic.Int32
	api := &fakeAPI{routes: apiRoutes{
		"POST /api/fw/local/session": func(map[string]any) (int, any) {
			return 200, sessionWithID("fws_"+string(rune('0'+sessions.Add(1))), "active", pinFor(read, "read"))
		},
		"POST /api/fw/local/calls": func(b map[string]any) (int, any) {
			if b["sessionId"] == "fws_1" {
				return conflict("package_changed")
			}
			return 200, map[string]any{"decision": "allow", "callId": "c9"}
		},
	}}
	g := newOnline(api)
	ctx := context.Background()
	if err := g.Start(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := g.Call(ctx, "read", json.RawMessage(`{}`))
	if err != nil || d.Kind != "allow" || d.CallID != "c9" || sessions.Load() != 2 {
		t.Errorf("%+v %v after %d sessions", d, err, sessions.Load())
	}
}

func TestUpstreamChangedIsHandledLikeAChangedPackage(t *testing.T) {
	read := def("read", "Reads")
	api := &fakeAPI{routes: apiRoutes{
		"POST /api/fw/local/session": func(map[string]any) (int, any) { return 200, sessionWithID("fws_1", "active", pinFor(read, "read")) },
		"POST /api/fw/local/calls":   func(map[string]any) (int, any) { return conflict("upstream_changed") },
	}}
	g := newOnline(api)
	if err := g.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	d, err := g.Call(context.Background(), "read", json.RawMessage(`{}`))
	if err != nil || d.Kind != "deny" || d.Reason != "upstream_changed" || !strings.Contains(d.Message, "administrator") {
		t.Errorf("%+v %v", d, err)
	}
	if n := len(api.bodies["POST /api/fw/local/session"]); n != 2 {
		t.Errorf("%d sessions", n)
	}
}

func TestASessionIsReopenedBeforeItsDayIsOut(t *testing.T) {
	read := def("read", "Reads")
	now := time.Now()
	var sessions atomic.Int32
	api := &fakeAPI{routes: apiRoutes{
		"POST /api/fw/local/session": func(map[string]any) (int, any) {
			return 200, sessionWithID("fws_"+string(rune('0'+sessions.Add(1))), "active", pinFor(read, "read"))
		},
		"POST /api/fw/local/calls": func(map[string]any) (int, any) { return 200, map[string]any{"decision": "allow", "callId": "c"} },
	}}
	g := newOnline(api)
	g.Now = func() time.Time { return now }
	if err := g.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	if _, err := g.Call(context.Background(), "read", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	calls := api.bodies["POST /api/fw/local/calls"]
	if sessions.Load() != 2 || calls[len(calls)-1]["sessionId"] != "fws_2" {
		t.Errorf("%d sessions, last call %v", sessions.Load(), calls)
	}
}
