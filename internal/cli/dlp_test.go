package cli

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDLPPolicyGet(t *testing.T) {
	packGateway(t, routeMap{"GET /api/admin/dlp/policy": jsonReply(200, `{"policy":{"mode":"monitor","rules":[{"id":"a"},{"id":"b"}]},"docHash":"h","version":4,"source":"ui","degraded":false}`)})
	out, err := runCommand(t, DLPCmd(), "policy", "get")
	if err != nil || !strings.Contains(out, "version 4: mode monitor, 2 rule(s)") {
		t.Errorf("get: %q %v", out, err)
	}
	if out, err := runCommand(t, DLPCmd(), "policy", "get", "--yaml"); err != nil || !strings.Contains(out, "mode: monitor") || !strings.Contains(out, "id: a") {
		t.Errorf("yaml: %q %v", out, err)
	}
	if out, err := runCommand(t, DLPCmd(), "policy", "get", "--json"); err != nil || !strings.Contains(out, `"version":4`) {
		t.Errorf("json: %q %v", out, err)
	}
}

func TestDLPPolicyApply(t *testing.T) {
	var impactQuery string
	ps := packGateway(t, routeMap{
		"GET /api/admin/dlp/policy": jsonReply(200, `{"policy":{"mode":"monitor","rules":[{"id":"keep","action":"flag"},{"id":"old","action":"flag"}]},"version":4}`),
		"POST /api/admin/dlp/impact": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
			impactQuery = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"scanned":120,"cut":false,"wouldBlock":2,"wouldHold":1,"wouldTransform":4,"rules":[{"ruleId":"no-iban","calls":2,"wouldBlock":2,"wouldHold":0,"wouldTransform":0}],"tools":[]}`)
		},
		"PUT /api/admin/dlp/policy": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"version":5,"docHash":"h2","created":true,"policy":{}}`)
		},
	})
	dir := t.TempDir()
	file := filepath.Join(dir, "dlp.yaml")
	_ = os.WriteFile(file, []byte("mode: enforce\nrules:\n  - id: keep\n    action: flag\n  - id: new\n    action: block\n"), 0o600)
	out, err := runCommand(t, DLPCmd(), "policy", "apply", file, "--dry-run")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"~ mode", "+ rules.new", "- rules.old", "blocked 2, held 1 and masked or tokenized 4", "no-iban: 2", "[dry-run] nothing was changed"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	if b := ps.body("POST /api/admin/dlp/impact", 0); b["draft"].(map[string]any)["mode"] != "enforce" || impactQuery != "days=7" || ps.count("PUT /api/admin/dlp/policy") != 0 {
		t.Errorf("dry run request = %v %q", b, impactQuery)
	}
	if out, err := runCommand(t, DLPCmd(), "policy", "apply", file); err != nil || !strings.Contains(out, "now version 5") {
		t.Errorf("apply: %q %v", out, err)
	}
	if b := ps.body("PUT /api/admin/dlp/policy", 0); b["document"].(map[string]any)["mode"] != "enforce" || len(b) != 1 {
		t.Errorf("put body = %v", b)
	}
	jf := filepath.Join(dir, "dlp.JSON")
	_ = os.WriteFile(jf, []byte(`{"mode":"monitor","rules":[]}`), 0o600)
	if _, err := runCommand(t, DLPCmd(), "policy", "apply", jf); err != nil || ps.body("PUT /api/admin/dlp/policy", 1)["document"].(map[string]any)["mode"] != "monitor" {
		t.Errorf("json file: %v", err)
	}
	if out, err := runCommand(t, DLPCmd(), "policy", "apply", file, "--json"); err != nil || !strings.Contains(out, `"version":5`) {
		t.Errorf("json: %q %v", out, err)
	}
	if _, err := runCommand(t, DLPCmd(), "policy", "apply", filepath.Join(dir, "none")); err == nil {
		t.Error("a missing file was applied")
	}
	t.Setenv("ZUANO_AGENT", "1")
	before := ps.count("PUT /api/admin/dlp/policy")
	if _, err := runCommand(t, DLPCmd(), "policy", "apply", file); exitCodeOf(err) != 10 {
		t.Errorf("agent apply: %v", err)
	}
	if _, err := runCommand(t, DLPCmd(), "policy", "apply", file, "--dry-run"); err != nil {
		t.Errorf("agent dry run: %v", err)
	}
	if ps.count("PUT /api/admin/dlp/policy") != before {
		t.Error("an agent's apply reached the gateway")
	}
}

func TestDLPPolicyApply_RefusalsAndTooBig(t *testing.T) {
	packGateway(t, routeMap{"PUT /api/admin/dlp/policy": jsonReply(422, `{"error":"policy_invalid","diagnostics":[{"message":"unknown detector","file":"dlp.yaml","line":3}]}`)})
	dir := t.TempDir()
	file := filepath.Join(dir, "dlp.yaml")
	_ = os.WriteFile(file, []byte("x: 1\n"), 0o600)
	out, err := runCommand(t, DLPCmd(), "policy", "apply", file)
	if exitCodeOf(err) != 40 || !strings.Contains(out, "dlp.yaml:3: unknown detector") {
		t.Errorf("invalid: %d %q %v", exitCodeOf(err), out, err)
	}
	big := filepath.Join(dir, "big.yaml")
	_ = os.WriteFile(big, []byte(strings.Repeat("a", 1<<20+1)), 0o600)
	if _, err := runCommand(t, DLPCmd(), "policy", "apply", big); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("big: %v", err)
	}
}

func TestDLPPolicyVersions(t *testing.T) {
	packGateway(t, routeMap{"GET /api/admin/dlp/policy/versions": jsonReply(200, `{"versions":[{"version":5,"createdAt":"2026-10-15","createdBy":"ann@example.com","source":"git","active":true},{"version":4}]}`)})
	out, err := runCommand(t, DLPCmd(), "policy", "versions")
	if err != nil || !strings.Contains(out, "yes") || !strings.Contains(out, "ann@example.com") {
		t.Errorf("%q %v", out, err)
	}
	if out, err := runCommand(t, DLPCmd(), "policy", "versions", "--json"); err != nil || !strings.Contains(out, `"versions"`) {
		t.Errorf("json: %q %v", out, err)
	}
}

func TestDLPTestReadsStandardInput(t *testing.T) {
	ps := packGateway(t, routeMap{"POST /api/admin/dlp/test": jsonReply(200, `{"findings":[{"class":"pii.financial.iban","detector":"iban","level":"high","path":"$.iban","preview":"SK31****7541","action":"block","ruleId":"no-financial-to-outward"}],"truncated":false,"outcome":"block","wouldOutcome":"block","enforced":true,"mode":"enforce","ruleIds":["no-financial-to-outward"],"summary":[{"class":"pii.financial.iban","count":1}],"message":"An IBAN would be blocked.","policyVersion":"v5"}`)})
	cmd := DLPCmd()
	cmd.SetIn(strings.NewReader(`{"to":"x","iban":"SK3112000000198742637541"}`))
	out, err := runCommand(t, cmd, "test", "--service", "gmail", "--tool", "send_email", "--direction", "out")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"pii.financial.iban", "SK31****7541", "block", "Decision: block", "An IBAN would be blocked."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	b := ps.body("POST /api/admin/dlp/test", 0)
	if b["direction"] != "outbound" || b["service"] != "gmail" || b["tool"] != "send_email" || b["json"] == nil || b["text"] != nil {
		t.Errorf("body = %v", b)
	}
	cmd = DLPCmd()
	cmd.SetIn(strings.NewReader("plain text with an email ann@example.com"))
	if _, err := runCommand(t, cmd, "test", "--direction", "in"); err != nil {
		t.Fatal(err)
	}
	if b := ps.body("POST /api/admin/dlp/test", 1); b["direction"] != "inbound" || b["text"] == nil || b["json"] != nil {
		t.Errorf("text body = %v", b)
	}
	cmd = DLPCmd()
	cmd.SetIn(strings.NewReader("12345"))
	if _, err := runCommand(t, cmd, "test"); err != nil || ps.body("POST /api/admin/dlp/test", 2)["text"] != "12345" {
		t.Errorf("a bare number is text: %v", err)
	}
	for name, in := range map[string]string{"empty": "  \n", "": ""} {
		cmd = DLPCmd()
		cmd.SetIn(strings.NewReader(in))
		if _, err := runCommand(t, cmd, "test"); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Errorf("%q: %v", name, err)
		}
	}
	cmd = DLPCmd()
	cmd.SetIn(strings.NewReader(strings.Repeat("a", maxDLPInput+1)))
	if _, err := runCommand(t, cmd, "test"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("big: %v", err)
	}
	if _, err := runCommand(t, DLPCmd(), "test", "--direction", "sideways"); err == nil {
		t.Error("bad direction")
	}
	cmd = DLPCmd()
	cmd.SetIn(strings.NewReader("x"))
	if out, err := runCommand(t, cmd, "test", "--json"); err != nil || !strings.Contains(out, `"outcome"`) {
		t.Errorf("json: %q %v", out, err)
	}
}

func TestDLPTestWithNothingFound(t *testing.T) {
	packGateway(t, routeMap{"POST /api/admin/dlp/test": jsonReply(200, `{"findings":[],"truncated":false,"outcome":"allow","wouldOutcome":"allow","enforced":true,"mode":"enforce","ruleIds":[],"summary":[],"message":"Nothing found.","policyVersion":"v5"}`)})
	cmd := DLPCmd()
	cmd.SetIn(strings.NewReader("hello"))
	if out, err := runCommand(t, cmd, "test"); err != nil || !strings.Contains(out, "Nothing sensitive found.") || !strings.Contains(out, "Decision: allow") {
		t.Errorf("%q %v", out, err)
	}
}

func TestDLPFindingsAndStats(t *testing.T) {
	var fq, sq string
	packGateway(t, routeMap{
		"GET /api/admin/dlp/findings": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
			fq = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"findings":[{"id":"fnd_1","ts":"2026-10-15T10:00:00Z","surface":"tool_input","direction":"outbound","service":"gmail","tool":"send_email","classes":{"pii.financial.iban":2},"detectors":[],"outcome":"blocked","ruleIds":[],"enforced":true,"policyVersion":"v5","truncated":false},{"id":"fnd_2","ts":"2026-10-15T10:01:00Z","service":"s","tool":"t","classes":{"secret.credential":1},"outcome":"flagged","enforced":false}],"nextCursor":"c2"}`)
		},
		"GET /api/admin/dlp/stats": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
			sq = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"groupBy":"service","from":"2026-10-08T00:00:00Z","to":"2026-10-15T00:00:00Z","groups":[{"key":"gmail","calls":12,"findings":14,"blocked":3,"held":1,"transformed":0,"enforced":12}],"cut":false}`)
		},
	})
	out, err := runCommand(t, DLPCmd(), "findings", "--since", "7d", "--class", "pii.*", "--service", "gmail")
	if err != nil || !strings.Contains(out, "fnd_1") || !strings.Contains(out, "gmail.send_email") || !strings.Contains(out, "flagged (monitor)") || !strings.Contains(out, "pii.financial.iban x2") || !strings.Contains(out, "--cursor c2") {
		t.Errorf("findings: %q %v", out, err)
	}
	for _, want := range []string{"class=pii.%2A", "service=gmail", "from=20"} {
		if !strings.Contains(fq, want) {
			t.Errorf("query %q lacks %q", fq, want)
		}
	}
	if out, err := runCommand(t, DLPCmd(), "stats", "--group-by", "service"); err != nil || !strings.Contains(out, "gmail") || !strings.Contains(out, "14") || !strings.Contains(sq, "groupBy=service") {
		t.Errorf("stats: %q %q %v", out, sq, err)
	}
	for _, args := range [][]string{{"findings", "--json"}, {"stats", "--json"}} {
		if out, err := runCommand(t, DLPCmd(), args...); err != nil || !strings.Contains(out, "{") {
			t.Errorf("%v: %q %v", args, out, err)
		}
	}
	for _, args := range [][]string{{"findings", "--since", "soon"}, {"findings", "--since", "0h"}, {"stats", "--group-by", "color"}, {"stats", "--since", "xd"}} {
		if _, err := runCommand(t, DLPCmd(), args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if _, err := parseSince("36h"); err != nil {
		t.Error(err)
	}
	if got, _ := parseSince("1d"); time.Since(got) < 23*time.Hour {
		t.Errorf("1d = %v", got)
	}
}

func TestDLPEmptyFindingsAndStats(t *testing.T) {
	packGateway(t, routeMap{
		"GET /api/admin/dlp/findings": jsonReply(200, `{"findings":[]}`),
		"GET /api/admin/dlp/stats":    jsonReply(200, `{"groupBy":"class","from":"a","to":"b","groups":[],"cut":false}`),
	})
	for _, v := range []string{"findings", "stats"} {
		if out, err := runCommand(t, DLPCmd(), v); err != nil || !strings.Contains(out, "No findings.") {
			t.Errorf("%s: %q %v", v, out, err)
		}
	}
}

func TestDLPFeedback(t *testing.T) {
	ps := packGateway(t, routeMap{"POST /api/dlp/findings/fnd_1/feedback": jsonReply(201, `{"feedback":{"id":"fbk_1"}}`)})
	if out, err := runCommand(t, DLPCmd(), "feedback", "fnd_1", "--false-positive", "--detector", "iban", "--scope", "tool", "--value-key", "vk1_abc"); err != nil || !strings.Contains(out, "Recorded false positive for fnd_1.") {
		t.Errorf("%q %v", out, err)
	}
	if b := ps.body("POST /api/dlp/findings/fnd_1/feedback", 0); b["verdict"] != "false_positive" || b["scope"] != "value_tool" || b["detector"] != "iban" || b["valueKey"] != "vk1_abc" {
		t.Errorf("body = %v", b)
	}
	if _, err := runCommand(t, DLPCmd(), "feedback", "fnd_1", "--true-positive", "--detector", "iban", "--value-key", "vk1_abc"); err != nil {
		t.Error(err)
	}
	if _, err := runCommand(t, DLPCmd(), "feedback", "fnd_1", "--false-positive", "--detector", "iban", "--scope", "path", "--path", "$.iban"); err != nil {
		t.Error(err)
	}
	if b := ps.body("POST /api/dlp/findings/fnd_1/feedback", 2); b["scope"] != "detector_tool_path" || b["path"] != "$.iban" {
		t.Errorf("path body = %v", b)
	}
	if out, err := runCommand(t, DLPCmd(), "feedback", "fnd_1", "--true-positive", "--detector", "iban", "--value-key", "k", "--json"); err != nil || !strings.Contains(out, `"feedback"`) {
		t.Errorf("json: %q %v", out, err)
	}
	for _, args := range [][]string{{"feedback", "fnd_1"}, {"feedback", "fnd_1", "--false-positive", "--true-positive", "--detector", "d"}, {"feedback", "fnd_1", "--false-positive", "--detector", "d", "--scope", "everything"}, {"feedback", "fnd_1", "--false-positive"}, {"feedback", "fnd_1", "--false-positive", "--detector", "d"}, {"feedback", "fnd_1", "--false-positive", "--detector", "d", "--scope", "path"}} {
		if _, err := runCommand(t, DLPCmd(), args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestDLPHashReadsTheValueFromStandardInput(t *testing.T) {
	ps := packGateway(t, routeMap{"POST /api/admin/dlp/hash": jsonReply(200, `{"detector":"iban","valueKey":"vk1_abc"}`)})
	cmd := DLPCmd()
	cmd.SetIn(strings.NewReader("SK3112000000198742637541\n"))
	out, err := runCommand(t, cmd, "hash", "--detector", "iban")
	if err != nil || strings.TrimSpace(out) != "vk1_abc" {
		t.Fatalf("%q %v", out, err)
	}
	if b := ps.body("POST /api/admin/dlp/hash", 0); b["value"] != "SK3112000000198742637541" || b["detector"] != "iban" {
		t.Errorf("body = %v", b)
	}
	cmd = DLPCmd()
	cmd.SetIn(strings.NewReader("v"))
	if out, err := runCommand(t, cmd, "hash", "--detector", "iban", "--json"); err != nil || !strings.Contains(out, `"valueKey"`) {
		t.Errorf("json: %q %v", out, err)
	}
	if _, err := runCommand(t, DLPCmd(), "hash"); err == nil {
		t.Error("no detector")
	}
	cmd = DLPCmd()
	cmd.SetIn(strings.NewReader(""))
	if _, err := runCommand(t, cmd, "hash", "--detector", "iban"); err == nil {
		t.Error("empty value")
	}
}

func TestConnectorsProfile(t *testing.T) {
	ps := packGateway(t, routeMap{
		"GET /api/admin/connectors/fakturoid/data-profile": jsonReply(200, `{"profile":{"service":"fakturoid","categories":["finance","customer_pii"],"subjects":["customers"],"residency":{"regions":["eu"],"basis":"org_verified"},"seeded":false,"override":null}}`),
		"GET /api/admin/connectors/gmail/data-profile":     jsonReply(200, `{"profile":{"service":"gmail","categories":["communications"],"subjects":[],"residency":{"regions":["eu","uk"],"basis":"org_verified"},"seeded":false,"override":null}}`),
		"PUT /api/admin/connectors/gmail/data-profile":     jsonReply(200, `{"profile":{}}`),
		"GET /api/admin/connectors/unknown/data-profile":   jsonReply(404, `{"error":"not_found","message":"No service \"unknown\"."}`),
	})
	out, err := runCommand(t, ConnectorsCmd(), "profile", "fakturoid")
	if err != nil || !strings.Contains(out, "fakturoid: finance, customer_pii data, residency eu (org_verified)") {
		t.Errorf("get: %q %v", out, err)
	}
	if out, err := runCommand(t, ConnectorsCmd(), "profile", "gmail", "--set-residency", "eu,uk", "--basis", "org_verified"); err != nil || !strings.Contains(out, "gmail: communications data, residency eu, uk") {
		t.Errorf("set: %q %v", out, err)
	}
	b := ps.body("PUT /api/admin/connectors/gmail/data-profile", 0)
	res, _ := b["residency"].(map[string]any)
	if res == nil || res["basis"] != "org_verified" || fmt.Sprint(res["regions"]) != "[eu uk]" || len(b) != 1 {
		t.Errorf("body = %v", b)
	}
	if out, err := runCommand(t, ConnectorsCmd(), "profile", "fakturoid", "--json"); err != nil || !strings.Contains(out, `"regions":["eu"]`) {
		t.Errorf("json: %q %v", out, err)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "profile", "unknown"); err == nil || !strings.Contains(err.Error(), "no data profile") {
		t.Errorf("unknown: %v", err)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "profile", "gmail", "--set-residency", "eu"); err == nil || !strings.Contains(err.Error(), "--basis") {
		t.Errorf("no basis: %v", err)
	}
	t.Setenv("ZUANO_AGENT", "1")
	if _, err := runCommand(t, ConnectorsCmd(), "profile", "gmail", "--set-residency", "eu", "--basis", "x"); exitCodeOf(err) != 10 {
		t.Errorf("agent: %v", err)
	}
}

func TestDLPListsReadTheItemsShape(t *testing.T) {
	packGateway(t, routeMap{
		"GET /api/admin/dlp/policy/versions": jsonReply(200, `{"items":[{"version":5,"docHash":"h","source":"api","sourceRef":null,"createdBy":"ann@example.com","createdAt":"2026-10-15","active":true}],"next_cursor":null}`),
		"GET /api/admin/dlp/findings":        jsonReply(200, `{"items":[{"id":"fnd_9","ts":"2026-10-15T10:00:00Z","service":"gmail","tool":"send_email","classes":{"pii.financial.iban":1},"outcome":"blocked","enforced":true}],"next_cursor":"c3"}`),
	})
	if out, err := runCommand(t, DLPCmd(), "policy", "versions"); err != nil || !strings.Contains(out, "ann@example.com") || !strings.Contains(out, "yes") {
		t.Errorf("versions: %q %v", out, err)
	}
	if out, err := runCommand(t, DLPCmd(), "findings"); err != nil || !strings.Contains(out, "fnd_9") || !strings.Contains(out, "--cursor c3") {
		t.Errorf("findings: %q %v", out, err)
	}
}

func TestDLPPolicyVersionsFollowTheCursor(t *testing.T) {
	packGateway(t, routeMap{
		"GET /api/admin/dlp/policy/versions": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("cursor") == "c2" {
				_, _ = io.WriteString(w, `{"items":[{"version":3,"createdBy":"bob@example.com","createdAt":"2026-10-01","source":"ui","active":false}],"next_cursor":null}`)
				return
			}
			_, _ = io.WriteString(w, `{"items":[{"version":5,"createdBy":"ann@example.com","createdAt":"2026-10-15","source":"api","active":true}],"next_cursor":"c2"}`)
		},
	})
	out, err := runCommand(t, DLPCmd(), "policy", "versions")
	if err != nil || !strings.Contains(out, "ann@example.com") || !strings.Contains(out, "bob@example.com") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestDLPFindingsJSONSaysOnStandardErrorThatMoreFollow(t *testing.T) {
	packGateway(t, routeMap{"GET /api/admin/dlp/findings": jsonReply(200, `{"items":[],"next_cursor":"c9"}`)})
	if out, err := runCommand(t, DLPCmd(), "findings", "--json"); err != nil || !strings.Contains(out, "More findings follow; continue with --cursor c9") {
		t.Errorf("%v %q", err, out)
	}
}
