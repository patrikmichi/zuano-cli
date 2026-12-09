package cli

import (
	"encoding/json"
	"github.com/spf13/cobra"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodPolicy = `version: 1
org: acme
risk:
  matrix:
    stripe: { write: approval }
`

func policyDir(t *testing.T, content string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pol")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "policy.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const planJSON = `{"id":"ppl_1","plan":{"baseReleaseId":"rel_9","classification":"mixed","changes":[{"path":"risk.matrix.stripe","kind":"tightening","file":"policy.yaml","line":4,"after":{"write":"approval"}}],
"loosening":[{"path":"x","kind":"loosening"}],"decisions":[{"service":"stripe","risk":"write","before":"off","after":"approval","direction":"tightening","identities":3,"tools":2,"byKind":{},"text":"t"}]},"markdown":"m","createdAt":"2026-12-01T00:00:00Z","expiresAt":"2026-12-01T01:00:00Z"}`

const noChangePlan = `{"id":"ppl_2","plan":{"baseReleaseId":"rel_9","classification":"neutral","changes":[]}}`

func policyGateway(t *testing.T, routes routeMap) *packServer {
	t.Helper()
	ps := packGateway(t, routes)
	old := policyPollDelay
	policyPollDelay = time.Millisecond
	t.Cleanup(func() { policyPollDelay = old })
	return ps
}

func TestPolicyInit(t *testing.T) {
	ps := policyGateway(t, routeMap{"GET /api/v1/policy/document": jsonReply(200, `{"releaseId":"rel_1","contentHash":"h","files":[{"path":"policy.yaml","content":"version: 1\norg: live\n"},{"path":"sub/agents.yaml","content":"rules: []\n"}]}`)})
	root := t.TempDir()
	dir := filepath.Join(root, "p")
	out, err := runCommand(t, PolicyCmd(), "init", "--dir", dir)
	if err != nil || !strings.Contains(out, "Wrote") {
		t.Fatalf("%q %v", out, err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "policy.yaml"))
	if !strings.HasPrefix(string(got), "# yaml-language-server: $schema="+ps.URL+"/schemas/policy/v1.json\nversion: 1\norg: my-org") {
		t.Errorf("policy.yaml = %q", got)
	}
	if _, err := runCommand(t, PolicyCmd(), "init", "--dir", dir); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second init: %v", err)
	}
	live := filepath.Join(root, "live")
	if _, err := runCommand(t, PolicyCmd(), "init", "--dir", live, "--from-live"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "policy.yaml")); !strings.Contains(string(got), "org: live") {
		t.Errorf("from live = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(live, "sub", "agents.yaml")); !strings.Contains(string(got), "rules: []") {
		t.Errorf("a file in a subdirectory = %q", got)
	}
	if _, err := runCommand(t, PolicyCmd(), "init", "--dir", live, "--from-live"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("from live over existing files: %v", err)
	}
	if _, err := runCommand(t, PolicyCmd(), "init", "--dir", filepath.Join(root, "x"), "--ci", "bitbucket"); err == nil {
		t.Error("an unknown CI provider was accepted")
	}
}

func TestPolicyInit_WritesAPipelineInTheWorkingDirectory(t *testing.T) {
	policyGateway(t, routeMap{})
	work := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	out, err := runCommand(t, PolicyCmd(), "init", "--dir", "pol", "--ci", "github")
	if err != nil || !strings.Contains(out, ".github/workflows/zuano-policy.yml") || !strings.Contains(out, "ZUANO_URL") {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(work, ".github", "workflows", "zuano-policy.yml")); err != nil {
		t.Error(err)
	}
	if _, err := runCommand(t, PolicyCmd(), "init", "--dir", "pol2", "--ci", "github"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("existing pipeline: %v", err)
	}
	if _, err := runCommand(t, PolicyCmd(), "init", "--dir", "pol3", "--ci", "gitlab"); err != nil {
		t.Error(err)
	}
}

func TestPolicyFmt(t *testing.T) {
	policyGateway(t, routeMap{})
	dir := policyDir(t, "version: 1\norg:    acme\nrisk:\n      matrix:\n            stripe: {write: approval}\n")
	if out, err := runCommand(t, PolicyCmd(), "fmt", "--dir", dir, "--check"); exitCodeOf(err) != 1 || !strings.Contains(out, "policy.yaml") {
		t.Errorf("check: exit %d %q %v", exitCodeOf(err), out, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "policy.yaml")); !strings.Contains(string(raw), "org:    acme") {
		t.Error("--check changed the file")
	}
	if out, err := runCommand(t, PolicyCmd(), "fmt", "--dir", dir); err != nil || !strings.Contains(out, "policy.yaml") {
		t.Errorf("fmt: %q %v", out, err)
	}
	if out, err := runCommand(t, PolicyCmd(), "fmt", "--dir", dir, "--check"); err != nil || strings.TrimSpace(out) != "" {
		t.Errorf("formatted: %q %v", out, err)
	}
	bad := policyDir(t, "a: [\n")
	if _, err := runCommand(t, PolicyCmd(), "fmt", "--dir", bad); exitCodeOf(err) != 40 {
		t.Errorf("syntax: %v", err)
	}
	if _, err := runCommand(t, PolicyCmd(), "fmt", "--dir", filepath.Join(t.TempDir(), "none")); exitCodeOf(err) != 40 {
		t.Errorf("missing: %v", err)
	}
}

func TestPolicyValidate(t *testing.T) {
	ps := policyGateway(t, routeMap{"POST /api/v1/policy/validate": jsonReply(200, `{"valid":true}`)})
	good := policyDir(t, goodPolicy)
	if out, err := runCommand(t, PolicyCmd(), "validate", "--dir", good); err != nil || !strings.Contains(out, "The policy is valid.") {
		t.Errorf("online: %q %v", out, err)
	}
	if b := ps.body("POST /api/v1/policy/validate", 0); len(b["files"].([]any)) != 1 {
		t.Errorf("body = %v", b)
	}
	if out, err := runCommand(t, PolicyCmd(), "validate", "--dir", good, "--offline"); err != nil || !strings.Contains(out, "match the schema") || ps.count("POST /api/v1/policy/validate") != 1 {
		t.Errorf("offline: %q %v", out, err)
	}
	bad := policyDir(t, "version: 1\norg: \"\"\nstray: 1\n")
	out, err := runCommand(t, PolicyCmd(), "validate", "--dir", bad)
	if exitCodeOf(err) != 40 || !strings.Contains(out, "policy.yaml:2:") || !strings.Contains(out, "policy.yaml:3: stray: unknown property") {
		t.Errorf("invalid: exit %d %q %v", exitCodeOf(err), out, err)
	}
	if _, err := runCommand(t, PolicyCmd(), "validate", "--dir", filepath.Join(t.TempDir(), "none")); exitCodeOf(err) != 40 {
		t.Errorf("missing: %v", err)
	}
	ps2 := policyGateway(t, routeMap{"POST /api/v1/policy/validate": jsonReply(422, `{"error":"policy_invalid","diagnostics":[{"code":"unknown_service","message":"unknown service nope","file":"policy.yaml","line":4}]}`)})
	_ = ps2
	out, err = runCommand(t, PolicyCmd(), "validate", "--dir", good)
	if exitCodeOf(err) != 40 || !strings.Contains(out, "policy.yaml:4: unknown service nope") {
		t.Errorf("online invalid: exit %d %q %v", exitCodeOf(err), out, err)
	}
	policyGateway(t, routeMap{"POST /api/v1/policy/validate": jsonReply(422, `{"error":"policy_invalid","diagnostics":[{"code":"policy_unknown_category","message":"not a data category","file":"policy.yaml","line":6}]}`)})
	out, err = runCommand(t, PolicyCmd(), "validate", "--dir", good)
	if exitCodeOf(err) != 40 || !strings.Contains(out, "policy.yaml:6: not a data category") {
		t.Errorf("unknown category: exit %d %q %v", exitCodeOf(err), out, err)
	}
	SetOffline(true)
	t.Cleanup(func() { SetOffline(false) })
	if out, err := runCommand(t, PolicyCmd(), "validate", "--dir", good); err != nil || !strings.Contains(out, "match the schema") {
		t.Errorf("--offline root flag: %q %v", out, err)
	}
}

func TestPolicyValidate_WithoutAGateway(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", "")
	t.Setenv("ZUANO_API_KEY", "")
	out, err := runCommand(t, PolicyCmd(), "validate", "--dir", policyDir(t, goodPolicy))
	if err != nil || !strings.Contains(out, "No gateway is configured") {
		t.Errorf("%q %v", out, err)
	}
}

func TestPolicyPlan(t *testing.T) {
	ps := policyGateway(t, routeMap{"POST /api/v1/policy/plan": jsonReply(200, planJSON), "GET /api/v1/policy/document": jsonReply(200, "x: 1\n")})
	dir := policyDir(t, goodPolicy)
	out, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir)
	if err != nil || !strings.Contains(out, "Policy plan (mixed): 1 change(s)") || !strings.Contains(out, "+ risk.matrix.stripe  policy.yaml:4") {
		t.Fatalf("table: %q %v", out, err)
	}
	if b := ps.body("POST /api/v1/policy/plan", 0); len(b["files"].([]any)) != 1 {
		t.Errorf("body = %v", b)
	}
	if out, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir, "--format", "markdown"); err != nil || !strings.Contains(out, "### Policy plan: mixed") {
		t.Errorf("markdown: %q %v", out, err)
	}
	if out, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir, "--format", "json"); err != nil || !strings.Contains(out, `"id":"ppl_1"`) {
		t.Errorf("json: %q %v", out, err)
	}
	outFile := filepath.Join(t.TempDir(), "plan.md")
	if out, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir, "--format", "markdown", "--out", outFile); err != nil || strings.TrimSpace(out) != "" {
		t.Errorf("out: %q %v", out, err)
	}
	if raw, _ := os.ReadFile(outFile); !strings.Contains(string(raw), "Policy plan") {
		t.Errorf("file = %q", raw)
	}
	if _, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir, "--fail-on-loosening"); exitCodeOf(err) != 1 {
		t.Errorf("fail-on-loosening: %v", err)
	}
	if _, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir, "--detailed-exitcode"); exitCodeOf(err) != 2 {
		t.Errorf("detailed: %v", err)
	}
	if _, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir, "--format", "xml"); err == nil {
		t.Error("bad format accepted")
	}
	if _, err := runCommand(t, PolicyCmd(), "plan", "--dir", policyDir(t, "version: 2\norg: acme\n")); exitCodeOf(err) != 40 {
		t.Errorf("local invalid: %v", err)
	}
}

func TestPolicyPlan_NoChangesAndServerRefusals(t *testing.T) {
	policyGateway(t, routeMap{"POST /api/v1/policy/plan": jsonReply(200, noChangePlan)})
	dir := policyDir(t, goodPolicy)
	if out, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir, "--detailed-exitcode"); err != nil || !strings.Contains(out, "No changes") {
		t.Errorf("no changes: %q %v", out, err)
	}
	policyGateway(t, routeMap{"POST /api/v1/policy/plan": jsonReply(422, `{"error":"policy_invalid","diagnostics":[{"message":"secret in policy","file":"policy.yaml","line":2}]}`)})
	out, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir)
	if exitCodeOf(err) != 40 || !strings.Contains(out, "policy.yaml:2: secret in policy") {
		t.Errorf("invalid: %d %q %v", exitCodeOf(err), out, err)
	}
	policyGateway(t, routeMap{"POST /api/v1/policy/plan": jsonReply(200, `{}`)})
	if _, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir); err == nil {
		t.Error("an empty plan was accepted")
	}
	policyGateway(t, routeMap{"POST /api/v1/policy/plan": jsonReply(402, `{"error":"plan_required","message":"needs Expert"}`)})
	if _, err := runCommand(t, PolicyCmd(), "plan", "--dir", dir); exitCodeOf(err) != 30 {
		t.Errorf("402: %v", err)
	}
}

func applyRoutes2(applyStatus int, applyBody string) routeMap {
	return routeMap{
		"POST /api/v1/policy/plan":     jsonReply(200, planJSON),
		"POST /api/v1/policy/releases": jsonReply(applyStatus, applyBody),
	}
}

func TestPolicyApply(t *testing.T) {
	ps := policyGateway(t, applyRoutes2(200, `{"changed":true,"release":{"id":"rel_10"}}`))
	dir := policyDir(t, goodPolicy)
	out, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir, "--auto-approve")
	if err != nil || !strings.Contains(out, "Applied as release rel_10.") {
		t.Fatalf("%q %v", out, err)
	}
	b := ps.body("POST /api/v1/policy/releases", 0)
	if b["expectedParentId"] != "rel_9" || b["planId"] != nil || len(b["files"].([]any)) != 1 {
		t.Errorf("body = %v", b)
	}
	if _, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir); err == nil {
		t.Error("applied without confirmation")
	}
	cmd := PolicyCmd()
	cmd.SetIn(strings.NewReader("y\n"))
	if out, err := runCommand(t, cmd, "apply", "--dir", dir); err != nil || !strings.Contains(out, "Apply this policy?") {
		t.Errorf("confirmed: %q %v", out, err)
	}
	t.Setenv("ZUANO_AGENT", "1")
	if _, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir, "--auto-approve"); exitCodeOf(err) != 10 {
		t.Errorf("agent: %v", err)
	}
}

func TestPolicyApply_NothingToApplyAndRefusals(t *testing.T) {
	policyGateway(t, routeMap{"POST /api/v1/policy/plan": jsonReply(200, noChangePlan)})
	dir := policyDir(t, goodPolicy)
	if out, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir, "--auto-approve"); err != nil || !strings.Contains(out, "No changes") {
		t.Errorf("%q %v", out, err)
	}
	for name, c := range map[string]struct {
		status int
		body   string
		exit   int
	}{
		"conflict": {409, `{"error":"policy_conflict"}`, 41},
		"git":      {409, `{"error":"policy_managed_in_git"}`, 42},
		"invalid":  {422, `{"error":"policy_invalid","diagnostics":[{"message":"bad"}]}`, 40},
		"other":    {500, `{"error":"boom"}`, 1},
	} {
		policyGateway(t, applyRoutes2(c.status, c.body))
		if _, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir, "--auto-approve"); exitCodeOf(err) != c.exit {
			t.Errorf("%s: exit %d, %v", name, exitCodeOf(err), err)
		}
	}
}

func TestPolicyApply_HeldForApproval(t *testing.T) {
	dir := policyDir(t, goodPolicy)
	status := "pending"
	routes := applyRoutes2(202, `{"pendingApplyId":"pap_1","url":"/admin/policy/pending/pap_1"}`)
	routes["GET /api/v1/policy/pending/pap_1"] = func(_ *packServer, w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"pap_1","status":"`+status+`","releaseId":"rel_11"}`)
	}
	ps := policyGateway(t, routes)

	_, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir, "--auto-approve")
	if exitCodeOf(err) != 12 || !strings.Contains(err.Error(), "apply --resume pap_1") {
		t.Errorf("not waiting: exit %d, %v", exitCodeOf(err), err)
	}
	out, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir, "--auto-approve", "--wait", "1")
	if exitCodeOf(err) != 12 || !strings.Contains(out, ps.URL+"/admin/policy/pending/pap_1") {
		t.Errorf("wait ran out: exit %d %q", exitCodeOf(err), out)
	}
	status = "approved"
	if out, err := runCommand(t, PolicyCmd(), "apply", "--dir", dir, "--auto-approve", "--wait", "5"); err != nil || !strings.Contains(out, "Approved and applied as release rel_11.") {
		t.Errorf("approved: %q %v", out, err)
	}
	status = "denied"
	if _, err := runCommand(t, PolicyCmd(), "apply", "--resume", "pap_1"); exitCodeOf(err) != 10 {
		t.Errorf("denied: %v", err)
	}
	status = "expired"
	if _, err := runCommand(t, PolicyCmd(), "apply", "--resume", "pap_1"); exitCodeOf(err) != 11 {
		t.Errorf("expired: %v", err)
	}
	status = "superseded"
	if _, err := runCommand(t, PolicyCmd(), "apply", "--resume", "pap_1"); exitCodeOf(err) != 41 {
		t.Errorf("superseded: %v", err)
	}
	status = "applied"
	if _, err := runCommand(t, PolicyCmd(), "apply", "--resume", "pap_1"); err != nil {
		t.Errorf("resume: %v", err)
	}
}

func TestPolicyApply_HeldWithoutAnID(t *testing.T) {
	policyGateway(t, applyRoutes2(202, `{}`))
	if _, err := runCommand(t, PolicyCmd(), "apply", "--dir", policyDir(t, goodPolicy), "--auto-approve"); err == nil || !strings.Contains(err.Error(), "did not say which") {
		t.Errorf("%v", err)
	}
}

func TestPolicyStatusReleasesRollbackFreezeExport(t *testing.T) {
	policyGateway(t, routeMap{
		"GET /api/v1/policy/status": jsonReply(200, `{"management":"git","activeRelease":{"id":"rel_5","seq":5,"source":"git","createdAt":"2026-10-01"},"repo":{"provider":"github","host":"github.com","repo":"acme/policy","branch":"main"},
		 "drift":{"live":{"source":"break_glass","actor":"ann@example.com","at":"2026-10-02"},"repo":{"status":"drift","reason":"head moved"},"integrity":null},"breakGlass":{"until":"2026-10-02","by":"ann@example.com","reason":"incident"},"pendingApplies":2}`),
		"GET /api/v1/policy/releases":                 jsonReply(200, `{"items":[{"id":"rel_5","seq":5,"source":"git","createdAt":"2026-10-01","active":true,"actorRef":"ci","reason":"merge"}],"nextCursor":"c2"}`),
		"GET /api/v1/policy/releases/rel_5":           jsonReply(200, `{"release":{"id":"rel_5","seq":5,"source":"git","createdAt":"2026-10-01","active":true,"actorRef":"ci","reason":"merge","changedSections":["risk"],"rolledBackTo":null}}`),
		"POST /api/v1/policy/releases/rel_4/rollback": jsonReply(200, `{"changed":true,"release":{"id":"rel_6"},"skippedUpstreams":["old-crm"]}`),
		"POST /api/v1/policy/releases/rel_3/rollback": jsonReply(200, `{"changed":false,"release":{"id":"rel_5"}}`),
		"POST /api/v1/policy/freeze":                  jsonReply(200, `{"changed":true,"release":{"id":"rel_8"}}`),
		"GET /api/v1/policy/document":                 jsonReply(200, `{"releaseId":"rel_5","contentHash":"h","files":[{"path":"policy.yaml","content":"version: 1\n"}]}`),
	})
	out, err := runCommand(t, PolicyCmd(), "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Managed in: git (acme/policy@main)", "Active release: rel_5 (git, 2026-10-01)", "changed outside a release by ann@example.com (break_glass)", "the repository is drift: head moved", "Break-glass: ann@example.com until 2026-10-02: incident", "2 apply(ies) waiting"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if out, err := runCommand(t, PolicyCmd(), "releases"); err != nil || !strings.Contains(out, "rel_5") || !strings.Contains(out, "merge") || !strings.Contains(out, "--cursor c2") {
		t.Errorf("releases: %q %v", out, err)
	}
	if out, err := runCommand(t, PolicyCmd(), "releases", "list"); err != nil || !strings.Contains(out, "ci") {
		t.Errorf("releases list: %q %v", out, err)
	}
	if out, err := runCommand(t, PolicyCmd(), "releases", "show", "rel_5"); err != nil || !strings.Contains(out, "changed: risk") || !strings.Contains(out, "active: true") {
		t.Errorf("show: %q %v", out, err)
	}
	for _, args := range [][]string{{"status", "--json"}, {"releases", "--json"}, {"releases", "show", "rel_5", "--json"}} {
		if out, err := runCommand(t, PolicyCmd(), args...); err != nil || !strings.Contains(out, "{") {
			t.Errorf("%v: %q %v", args, out, err)
		}
	}
	if out, err := runCommand(t, PolicyCmd(), "rollback", "rel_4", "--yes"); err != nil || !strings.Contains(out, "rel_6") || !strings.Contains(out, "old-crm") {
		t.Errorf("rollback: %q %v", out, err)
	}
	if out, err := runCommand(t, PolicyCmd(), "rollback", "rel_3", "--yes"); err != nil || !strings.Contains(out, "Nothing to roll back") {
		t.Errorf("rollback unchanged: %q %v", out, err)
	}
	if _, err := runCommand(t, PolicyCmd(), "rollback", "rel_4"); err == nil {
		t.Error("rolled back without confirmation")
	}
	if out, err := runCommand(t, PolicyCmd(), "freeze", "--yes"); err != nil || !strings.Contains(out, "Frozen.") {
		t.Errorf("freeze: %q %v", out, err)
	}
	if out, err := runCommand(t, PolicyCmd(), "export", "--format", "json"); err != nil || !strings.Contains(out, `"files"`) {
		t.Errorf("export: %q %v", out, err)
	}
	if out, err := runCommand(t, PolicyCmd(), "export"); err != nil || !strings.Contains(out, "# file: policy.yaml\nversion: 1") {
		t.Errorf("export yaml: %q %v", out, err)
	}
	if _, err := runCommand(t, PolicyCmd(), "export", "--format", "toml"); err == nil {
		t.Error("bad export format")
	}
	t.Setenv("ZUANO_AGENT", "1")
	for _, args := range [][]string{{"rollback", "rel_4", "--yes"}, {"freeze", "--yes"}} {
		if _, err := runCommand(t, PolicyCmd(), args...); exitCodeOf(err) != 10 {
			t.Errorf("%v under an agent: %v", args, err)
		}
	}
	if out, err := runCommand(t, PolicyCmd(), "status"); err != nil || out == "" {
		t.Errorf("agent may read status: %q %v", out, err)
	}
}

func TestPolicyRoutesOnlyABrowserSessionMayCallSayWhereToGo(t *testing.T) {
	policyGateway(t, routeMap{
		"GET /api/v1/policy/status":   jsonReply(403, `{"error":"browser_session_required","message":"This needs a signed-in browser session; a token cannot do it."}`),
		"GET /api/v1/policy/document": jsonReply(403, `{"error":"browser_session_required","message":"x"}`),
	})
	for _, args := range [][]string{{"status"}, {"export"}} {
		_, err := runCommand(t, PolicyCmd(), args...)
		if err == nil || !strings.Contains(err.Error(), "signed-in browser session") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestPolicyInitRefusesAFileOutsideTheDirectory(t *testing.T) {
	policyGateway(t, routeMap{"GET /api/v1/policy/document": jsonReply(200, `{"releaseId":null,"contentHash":"h","files":[{"path":"../escape.yaml","content":"x"}]}`)})
	dir := filepath.Join(t.TempDir(), "p")
	if _, err := runCommand(t, PolicyCmd(), "init", "--dir", dir, "--from-live"); err == nil || !strings.Contains(err.Error(), "outside the directory") {
		t.Errorf("%v", err)
	}
}

func TestCISignInExchangesTheJobsOIDCToken(t *testing.T) {
	var exchanged map[string]any
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oidc":
			if r.Header.Get("Authorization") != "Bearer reqtoken" || r.URL.Query().Get("audience") == "" {
				w.WriteHeader(401)
				return
			}
			_, _ = io.WriteString(w, `{"value":"gh.jwt.token"}`)
		case "/api/policy/ci/token":
			_ = json.NewDecoder(r.Body).Decode(&exchanged)
			if exchanged["idToken"] == "bad" {
				w.WriteHeader(403)
				_, _ = io.WriteString(w, `{"error":"repository not connected"}`)
				return
			}
			_, _ = io.WriteString(w, `{"token":"workload-token","expiresIn":600}`)
		case "/api/v1/policy/freeze":
			if r.Header.Get("Authorization") != "Bearer workload-token" {
				w.WriteHeader(401)
				return
			}
			_, _ = io.WriteString(w, `{"changed":true,"release":{"id":"rel_1"}}`)
		}
	}))
	t.Cleanup(gw.Close)
	oldHTTP := ciHTTP
	ciHTTP = func() *http.Client { return http.DefaultClient }
	t.Cleanup(func() { ciHTTP = oldHTTP })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", gw.URL)
	t.Setenv("ZUANO_API_KEY", "")
	t.Setenv("ZUANO_EMAIL", "")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", gw.URL+"/oidc?x=1")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "reqtoken")
	out, err := runCommand(t, PolicyCmd(), "freeze", "--yes")
	if err != nil || !strings.Contains(out, "Frozen") {
		t.Fatalf("github: %q %v", out, err)
	}
	if exchanged["provider"] != "github" || exchanged["idToken"] != "gh.jwt.token" {
		t.Errorf("exchange = %v", exchanged)
	}

	t.Setenv("ZUANO_API_KEY", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("GITLAB_CI", "true")
	t.Setenv("ZUANO_ID_TOKEN", "bad")
	if _, err := runCommand(t, PolicyCmd(), "freeze", "--yes"); err == nil || !strings.Contains(err.Error(), "did not accept this job's OIDC token") || !strings.Contains(err.Error(), "repository not connected") {
		t.Errorf("rejected: %v", err)
	}
	t.Setenv("ZUANO_API_KEY", "")
	t.Setenv("ZUANO_ID_TOKEN", "gl.jwt")
	if _, err := runCommand(t, PolicyCmd(), "freeze", "--yes"); err != nil || exchanged["provider"] != "gitlab" {
		t.Errorf("gitlab: %v %v", err, exchanged)
	}
}

func TestCISignInWithoutAToken(t *testing.T) {
	policyDirectory := policyDir(t, goodPolicy)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZUANO_URL", "https://gateway.invalid")
	t.Setenv("ZUANO_API_KEY", "")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("ZUANO_ID_TOKEN", "")
	out, err := runCommand(t, PolicyCmd(), "plan", "--dir", policyDirectory)
	if err != nil || !strings.Contains(out, "Plan skipped: this CI job has no OIDC token") {
		t.Errorf("plan: %q %v", out, err)
	}
	if _, err := runCommand(t, PolicyCmd(), "freeze", "--yes"); err == nil || !strings.Contains(err.Error(), "no OIDC token") {
		t.Errorf("status: %v", err)
	}
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("CI", "")
	t.Setenv("GITLAB_CI", "")
	if runningInCI() {
		t.Error("not in CI")
	}
}

// The gateway lists a policy's problems as `diagnostics`; a section it refuses
// answers with a sentence only. Both end with status 40 and show what is wrong.
func TestPolicyValidate_ReadsTheGatewaysDiagnostics(t *testing.T) {
	good := policyDir(t, goodPolicy)
	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"diagnostics": {
			`{"error":"policy_invalid","message":"The policy does not compile: 2 problems.","diagnostics":[{"code":"policy_widening","message":"widens the platform floor","file":"policy.yaml","line":4,"path":"risk.matrix.stripe"},{"code":"secret_in_policy","message":"a credential is in the file","file":"policy.yaml","line":9,"path":"a2a.token"}]}`,
			[]string{"policy.yaml:4: widens the platform floor", "policy.yaml:9: a credential is in the file", "(2 problem(s))"},
		},
		"sentence only": {
			`{"error":"policy_invalid","message":"firewall: unknown upstream nope"}`,
			[]string{"firewall: unknown upstream nope"},
		},
	} {
		policyGateway(t, routeMap{"POST /api/v1/policy/validate": jsonReply(422, c.body)})
		out, err := runCommand(t, PolicyCmd(), "validate", "--dir", good)
		if exitCodeOf(err) != 40 {
			t.Errorf("%s: exit %d (%v)", name, exitCodeOf(err), err)
			continue
		}
		all := out + err.Error()
		for _, want := range c.want {
			if !strings.Contains(all, want) {
				t.Errorf("%s: output lacks %q:\n%s%v", name, want, out, err)
			}
		}
	}
}

// Every code the gateway gives a policy diagnostic ends the command with the
// policy status, whatever the code says about the problem.
func TestPolicyValidate_EveryDiagnosticCodeEndsWithThePolicyStatus(t *testing.T) {
	good := policyDir(t, goodPolicy)
	for _, code := range []string{
		"policy_syntax", "policy_duplicate_key", "policy_invalid", "policy_version", "policy_org_mismatch", "policy_kind_unknown",
		"policy_kind_version", "policy_kind_duplicate", "policy_unknown_reference", "policy_unknown_category", "policy_widening",
		"policy_duplicate_id", "policy_too_large", "secret_in_policy", "plan_required", "policy_pack_unknown", "pack_unverified",
		"policy_pack_invalid", "policy_pack_deny_removed", "policy_pack_remove_unknown",
	} {
		policyGateway(t, routeMap{"POST /api/v1/policy/validate": jsonReply(422, `{"error":"policy_invalid","message":"m","diagnostics":[{"code":"`+code+`","message":"problem","file":"policy.yaml","line":2,"path":"a.b"}]}`)})
		out, err := runCommand(t, PolicyCmd(), "validate", "--dir", good)
		if exitCodeOf(err) != 40 || !strings.Contains(out, "policy.yaml:2: problem") {
			t.Errorf("%s: exit %d, %q, %v", code, exitCodeOf(err), out, err)
		}
	}
}

// The gateway answers a release's diff as the move from `against` to that
// release. The stripe write mode goes off -> approval from rel_a to rel_b (a
// tightening) and approval -> allowed from rel_b to rel_c (a loosening).
func TestReleaseDiffsRunInTheDirectionTheyAreNamed(t *testing.T) {
	ps := policyGateway(t, routeMap{
		// a -> b: what moving from rel_a to rel_b changes.
		"GET /api/v1/policy/releases/rel_b/diff": jsonReply(200, `{"changes":[{"path":"risk.matrix.stripe.write","kind":"tightening","before":"off","after":"approval"},{"path":"groups.new","kind":"neutral","before":null,"after":{}}]}`),
		// rel_a measured from rel_b is the reverse move, which the gateway judges itself.
		"GET /api/v1/policy/releases/rel_a/diff": jsonReply(200, `{"changes":[{"path":"risk.matrix.stripe.write","kind":"loosening","before":"approval","after":"off"},{"path":"groups.new","kind":"neutral","before":{},"after":null}]}`),
		"GET /api/v1/policy/status":              jsonReply(200, `{"management":"dashboard","activeRelease":{"id":"rel_5","seq":5,"source":"api","createdAt":"2026-10-01"},"drift":{}}`),
		// live -> rel_5: the live policy is stricter than the release, so reaching the release loosens.
		"GET /api/v1/policy/releases/rel_5/diff": jsonReply(200, `{"changes":[{"path":"risk.matrix.stripe.write","kind":"loosening","before":"approval","after":"allowed"},{"path":"groups.old","kind":"neutral","before":null,"after":{"x":1}}]}`),
	})
	if out, err := runCommand(t, PolicyCmd(), "releases", "diff", "rel_a", "rel_b"); err != nil ||
		!strings.Contains(out, `~ risk.matrix.stripe.write: "off" -> "approval"  [tightening]`) || !strings.Contains(out, "+ groups.new: - -> {}  [neutral]") {
		t.Errorf("a -> b: %q %v", out, err)
	}
	if got := ps.count("GET /api/v1/policy/releases/rel_b/diff"); got != 1 {
		t.Errorf("a -> b asked the gateway about rel_b %d times", got)
	}
	if out, err := runCommand(t, PolicyCmd(), "releases", "diff", "rel_b", "rel_a"); err != nil ||
		!strings.Contains(out, `~ risk.matrix.stripe.write: "approval" -> "off"  [loosening]`) || !strings.Contains(out, "- groups.new: {} -> -  [neutral]") {
		t.Errorf("b -> a: %q %v", out, err)
	}

	// Active release -> live is the gateway's live -> active turned around.
	out, err := runCommand(t, PolicyCmd(), "diff", "--live")
	if err != nil || !strings.Contains(out, `~ risk.matrix.stripe.write: "allowed" -> "approval"  [tightening]`) || !strings.Contains(out, "- groups.old: {\"x\":1} -> -  [neutral]") {
		t.Errorf("diff --live: %q %v", out, err)
	}
	if strings.Contains(out, "loosening") {
		t.Errorf("the direction was not reversed:\n%s", out)
	}
	raw, err := runCommand(t, PolicyCmd(), "diff", "--live", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Changes []struct {
			Path, Kind    string
			Before, After json.RawMessage
		} `json:"changes"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || len(doc.Changes) != 2 {
		t.Fatalf("--json: %q %v", raw, err)
	}
	if c := doc.Changes[0]; c.Kind != "tightening" || string(c.Before) != `"allowed"` || string(c.After) != `"approval"` {
		t.Errorf("--json change = %+v", c)
	}
	if c := doc.Changes[1]; c.Kind != "neutral" || string(c.Before) != `{"x":1}` || string(c.After) != "null" {
		t.Errorf("--json removed entry = %+v", c)
	}
	// A release against the live policy needs no reversal when live is the start.
	if out, err := runCommand(t, PolicyCmd(), "releases", "diff", "live", "rel_5"); err != nil || !strings.Contains(out, "[loosening]") {
		t.Errorf("live -> rel_5: %q %v", out, err)
	}
	if _, err := runCommand(t, PolicyCmd(), "diff"); err == nil {
		t.Error("diff without --live")
	}
	if _, err := runCommand(t, PolicyCmd(), "releases", "diff", "live", "live"); err == nil {
		t.Error("live against live")
	}
}

func TestCommandsWhoseRouteTheGatewayLacksSaySoInsteadOfA404(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		cmd  func() *cobra.Command
		want string
	}{
		"audit verify":         {[]string{"verify"}, AuditCmd, "does not support verifying the audit log yet"},
		"policy explain":       {[]string{"explain", "stripe", "create_refund"}, PolicyCmd, "does not support explaining a call against the risk policy yet"},
		"policy releases diff": {[]string{"releases", "diff", "rel_2", "rel_1"}, PolicyCmd, "does not support comparing policy releases yet"},
	} {
		t.Run(name, func(t *testing.T) {
			ps := policyGateway(t, routeMap{})
			ps.lenient = true
			_, err := runCommand(t, tc.cmd(), tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "404") || exitCodeOf(err) != 1 {
				t.Errorf("exit %d, err = %v", exitCodeOf(err), err)
			}
		})
	}
}

func TestReleaseDiffRefusalsKeepTheGatewaysSentence(t *testing.T) {
	policyGateway(t, routeMap{
		"GET /api/v1/policy/releases/rel_1/diff": jsonReply(409, `{"error":"policy_release_unverified","message":"Release rel_2 does not match its signature."}`),
		"GET /api/v1/policy/releases/rel_4/diff": jsonReply(503, `{"error":"policy_signing_unavailable","message":"Releases cannot be checked right now."}`),
	})
	for to, want := range map[string]string{"rel_1": "does not match its signature", "rel_4": "cannot be checked right now"} {
		_, err := runCommand(t, PolicyCmd(), "releases", "diff", "rel_0", to)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "does not support") {
			t.Errorf("%s: %v", to, err)
		}
	}
}
