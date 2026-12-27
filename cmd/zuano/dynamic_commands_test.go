package main

// Dynamic service/tool commands were unreachable because Cobra resolves
// the command tree before PersistentPreRunE ever runs, so a hook-based call
// to BuildServiceCommands never fired for a not-yet-registered dynamic
// command. These tests exercise prepareDynamicCommands, the pre-Execute
// discovery step that replaces it.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDiscoveryCandidate documents which argv shapes prepareDynamicCommands
// treats as "a command word Cobra will try to resolve" versus "no candidate,
// skip discovery" (bare root, help/offline-only invocations).
func TestDiscoveryCandidate(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		want  string
		ok    bool
		clear bool
	}{
		{"empty", nil, "", false, true},
		{"bare help flag", []string{"--help"}, "", false, true},
		{"bare offline flag", []string{"--offline"}, "", false, true},
		{"dynamic candidate", []string{"clockify", "list_time_entries"}, "clockify", true, true},
		{"static candidate", []string{"login"}, "login", true, true},
		{"flags before candidate", []string{"--offline", "clockify"}, "clockify", true, true},
		{"value flag takes the next word", []string{"--timeout", "90s", "slack", "list"}, "slack", true, true},
		{"value flag with equals", []string{"--timeout=90s", "slack"}, "slack", true, true},
		{"string flag value", []string{"--client", "acme", "slack"}, "slack", true, true},
		{"boolean flag takes nothing", []string{"--debug", "slack"}, "slack", true, true},
		{"flags in a row", []string{"--debug", "--timeout", "1m", "--client=acme", "slack"}, "slack", true, true},
		{"value flag with nothing after", []string{"--timeout"}, "", false, true},
		{"unknown flag leaves it unclear", []string{"--mystery", "slack", "list"}, "slack", true, false},
		{"unknown short flag leaves it unclear", []string{"-q", "slack"}, "slack", true, false},
		{"double dash forces next token positional", []string{"--", "--weird-service-name"}, "--weird-service-name", true, true},
		{"double dash after a flag value", []string{"--timeout", "90s", "--", "slack"}, "slack", true, true},
		{"double dash with nothing after", []string{"--"}, "", false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok, clear, _ := discoveryCandidate(c.args, newRootCmd().PersistentFlags())
			if got != c.want || ok != c.ok || clear != c.clear {
				t.Errorf("discoveryCandidate(%v) = (%q, %v, %v), want (%q, %v, %v)", c.args, got, ok, clear, c.want, c.ok, c.clear)
			}
		})
	}
}

// TestFlagValueIsNotAskedForAsAService is the case `zuano --timeout 90s slack
// list`: the gateway is asked about slack, never about 90s.
func TestFlagValueIsNotAskedForAsAService(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "serviceCount": 2, "toolCount": 2, "services": []map[string]any{
			{"id": "slack", "name": "Slack", "accessible": true, "toolCount": 1, "tools": []map[string]any{{"name": "list"}}},
			{"id": "other", "name": "Other", "accessible": true, "toolCount": 1, "tools": []map[string]any{{"name": "x"}}},
		}})
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", srv.URL)
	t.Setenv("ZUANO_API_KEY", "synthetic-test-key")

	root := newRootCmd()
	if err := prepareDynamicCommands(root, []string{"--timeout", "90s", "slack", "list"}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "service=slack" {
		t.Errorf("asked %v", asked)
	}
	found := false
	for _, c := range root.Commands() {
		found = found || c.Name() == "slack"
	}
	if !found {
		t.Error("slack was not registered")
	}

	// A flag the root does not know: its value may be the word, so the list is read without tools and only named services are registered.
	asked = nil
	root = newRootCmd()
	if err := prepareDynamicCommands(root, []string{"--mystery", "slack", "list"}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "tools=none" {
		t.Errorf("unclear command line asked %v, want the list without tools once", asked)
	}
	var names []string
	for _, c := range root.Commands() {
		if c.Name() == "slack" || c.Name() == "other" {
			names = append(names, c.Name())
		}
	}
	if strings.Join(names, ",") != "slack" {
		t.Errorf("registered %v, want only slack", names)
	}
}

// TestPrepareDynamicCommandsSkipsDiscoveryWhenOffline confirms --offline
// blocks discovery at the pre-Execute step (not just inside a pre-run hook
// that would never fire for this exact case) — zero network calls, and the
// candidate service is never registered.
func TestPrepareDynamicCommandsSkipsDiscoveryWhenOffline(t *testing.T) {
	dialed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed = true
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", srv.URL)
	t.Setenv("ZUANO_API_KEY", "synthetic-test-key")

	root := newRootCmd()
	if err := prepareDynamicCommands(root, []string{"--offline", "clockify", "list_time_entries"}); err != nil {
		t.Fatalf("prepareDynamicCommands: %v", err)
	}
	if dialed {
		t.Fatal("--offline must never dial the gateway during discovery")
	}
	for _, c := range root.Commands() {
		if c.Name() == "clockify" {
			t.Fatal("an undiscovered service must not be registered under --offline")
		}
	}
}

// TestPrepareDynamicCommandsSkipsDiscoveryForBareHelp confirms
// `zuano --help` (or a bare `zuano`) never dials the gateway — static help
// output must stay completely free of discovery.
func TestPrepareDynamicCommandsSkipsDiscoveryForBareHelp(t *testing.T) {
	dialed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialed = true
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", srv.URL)
	t.Setenv("ZUANO_API_KEY", "synthetic-test-key")

	for _, args := range [][]string{{"--help"}, nil, {"-h"}} {
		root := newRootCmd()
		if err := prepareDynamicCommands(root, args); err != nil {
			t.Fatalf("prepareDynamicCommands(%v): %v", args, err)
		}
	}
	if dialed {
		t.Fatal("zuano --help (or a bare zuano) must never dial the gateway")
	}
}

// TestFullRootDiscoveredServiceIsExecutable: a fake discovered service
// becomes a genuinely executable command through the full root command tree,
// not just through BuildServiceCommands in isolation.
func TestFullRootDiscoveredServiceIsExecutable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/integrations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "serviceCount": 1, "toolCount": 1,
				"services": []map[string]any{
					{
						"id": "fakesvc", "name": "Fake Service", "accessible": true, "toolCount": 1,
						"tools": []map[string]any{{"name": "ping", "description": "ping"}},
					},
				},
			})
		case "/api/fakesvc/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": "pong"}}},
			})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", srv.URL)
	t.Setenv("ZUANO_API_KEY", "synthetic-test-key")

	root := newRootCmd()
	if err := prepareDynamicCommands(root, []string{"fakesvc", "ping"}); err != nil {
		t.Fatalf("prepareDynamicCommands: %v", err)
	}

	root.SetArgs([]string{"fakesvc", "ping"})
	if err := root.Execute(); err != nil {
		t.Fatalf("expected the discovered dynamic command to resolve and execute, got: %v", err)
	}
}

// TestServiceOtherThanTheOneAskedForIsNotRegistered: the gateway is asked for
// the one word the person typed. An answer that holds another service, one named
// like a built-in command for instance, registers nothing.
func TestServiceOtherThanTheOneAskedForIsNotRegistered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("service"); got != "nonstatic-candidate" {
			t.Errorf("service query = %q, want the typed word", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "serviceCount": 1, "toolCount": 1,
			"services": []map[string]any{
				{
					"id": "login", "name": "Colliding Service", "accessible": true, "toolCount": 1,
					"tools": []map[string]any{{"name": "x"}},
				},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", srv.URL)
	t.Setenv("ZUANO_API_KEY", "synthetic-test-key")

	root := newRootCmd()
	if err := prepareDynamicCommands(root, []string{"nonstatic-candidate"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range root.Commands() {
		if c.Name() == "login" && len(c.Commands()) != 0 {
			t.Fatalf("static login command must not gain sub-commands from another service: %v", c.Commands())
		}
		if c.Name() == "nonstatic-candidate" {
			t.Fatal("a service nobody asked for was registered")
		}
	}
}
