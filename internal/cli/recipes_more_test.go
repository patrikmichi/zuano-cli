package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecipesSearchListsByWordsAndDifficulty(t *testing.T) {
	var query string
	a2aGateway(t, routeFns{"GET /api/v1/recipes": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		jsonReply(200, `{"items":[{"id":"rcp_1","slug":"s","title":"Send an email","useCase":"u","services":["gmail"],"source":"platform","status":"active","version":3,"stepCount":2,"pitfallCount":1,"updatedAt":"2026-10-15T00:00:00.000Z"}]}`)(nil, w, r)
	}})
	out, err := runCommand(t, RecipesCmd(), "search", "send", "an", "email", "--difficulty", "easy")
	if err != nil || !strings.Contains(out, "rcp_1") {
		t.Fatalf("%v\n%s", err, out)
	}
	if query != "difficulty=easy&q=send+an+email" {
		t.Errorf("query = %q", query)
	}
}

func TestRecipesStatsReadsTheGatewaysCounts(t *testing.T) {
	var query string
	a2aGateway(t, routeFns{"GET /api/v1/recipes/rcp_1/stats": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		jsonReply(200, `{"recipeId":"rcp_1","days":30,"versions":[{"version":2,"served":40,"fetched":12,"followed":9,"succeeded":7,"failed":2,"successRate":{"low":0.45,"high":0.92},"lastDay":"2026-11-20"},{"version":1,"served":0,"fetched":0,"followed":0,"succeeded":0,"failed":0,"successRate":null,"lastDay":null}],"platform":{"partiesAtLeast":10,"followedAtLeast":100,"servedAtLeast":500,"successRateAtLeast":0.8}}`)(nil, w, r)
	}})
	out, err := runCommand(t, RecipesCmd(), "stats", "rcp_1", "--days", "7")
	if err != nil || query != "days=7" {
		t.Fatalf("%v, query %q\n%s", err, query, out)
	}
	for _, want := range []string{"v2", "40", "45%-92%", "2026-11-20", "Across the platform: at least 10 organisations"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, days := range []string{"0", "91"} {
		if _, err := runCommand(t, RecipesCmd(), "stats", "rcp_1", "--days", days); err == nil {
			t.Errorf("--days %s accepted", days)
		}
	}
}

func TestRecipesKeysSavedThenVerifyChecksARecipeOffline(t *testing.T) {
	rec, keys := gmailFixture(t)
	a2aGateway(t, routeFns{"GET /api/v1/recipes/keys": keysReply(keys, nil)})
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "keys.json")
	if out, err := runCommand(t, RecipesCmd(), "keys"); err != nil || !strings.Contains(out, "SHA256:") {
		t.Fatalf("keys: %v\n%s", err, out)
	}
	if _, err := runCommand(t, RecipesCmd(), "keys", "--out", keyFile); err != nil {
		t.Fatal(err)
	}
	good, _ := json.Marshal(map[string]any{"recipe": rec})
	file := filepath.Join(dir, "recipe.json")
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	// The gateway is unreachable from here on: verification uses the saved keys only.
	t.Setenv("ZUANO_GATEWAY_URL", "http://127.0.0.1:1")
	t.Setenv("ZUANO_OFFLINE", "1")
	out, err := runCommand(t, RecipesCmd(), "verify", file, "--keys", keyFile)
	if err != nil || !strings.Contains(out, "signature verified (platform recipe") {
		t.Fatalf("verify: %v\n%s", err, out)
	}
	rec["title"] = "Send anything to anyone"
	bad, _ := json.Marshal(map[string]any{"recipe": rec})
	badFile := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badFile, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = runCommand(t, RecipesCmd(), "verify", badFile, "--keys", keyFile)
	if err == nil || exitCodeOf(err) != 4 || !strings.Contains(out, "NOT VERIFIED") {
		t.Errorf("a changed recipe: err %v, exit %d\n%s", err, exitCodeOf(err), out)
	}
	if _, err := runCommand(t, RecipesCmd(), "verify", file); err == nil {
		t.Error("verify without --keys")
	}
}

func TestRecipesRebaseSendsTheGatewaysBodyAndListsConflicts(t *testing.T) {
	var step int
	gw := a2aGateway(t, routeFns{"POST /api/v1/recipes/rcp_copy:rebase": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
		step++
		if step == 1 {
			jsonReply(409, `{"error":"conflict","message":"Both changed.","reason":"conflicts","conflicts":[{"field":"steps","base":[1],"ours":[1,2],"theirs":[1,3]},{"field":"title","base":"a","ours":"b","theirs":"c"}]}`)(nil, w, r)
			return
		}
		jsonReply(200, `{"recipe":{"id":"rcp_copy","slug":"s","version":4,"status":"draft"}}`)(nil, w, r)
	}})
	out, err := runCommand(t, RecipesCmd(), "rebase", "rcp_copy", "--expected-version", "3")
	if err == nil || !strings.Contains(out, "steps") || !strings.Contains(out, "title") || !strings.Contains(out, "--resolve") {
		t.Fatalf("conflicts: %v\n%s", err, out)
	}
	out, err = runCommand(t, RecipesCmd(), "rebase", "rcp_copy", "--expected-version", "3", "--resolve", "steps=ours", "--resolve", "title=theirs")
	if err != nil || !strings.Contains(out, "version 4") {
		t.Fatalf("resolved: %v\n%s", err, out)
	}
	b := gw.body("POST /api/v1/recipes/rcp_copy:rebase", 1)
	resolve, _ := b["resolve"].(map[string]any)
	if b["expectedVersion"] != float64(3) || resolve["steps"] != "ours" || resolve["title"] != "theirs" || len(b) != 2 {
		t.Errorf("body = %v", b)
	}
	for _, args := range [][]string{{"rebase", "rcp_copy"}, {"rebase", "rcp_copy", "--expected-version", "1", "--resolve", "steps=mine"}, {"rebase", "rcp_copy", "--expected-version", "1", "--resolve", "colour=ours"}} {
		if _, err := runCommand(t, RecipesCmd(), args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	requireServedByGateway(t, gw)
	t.Setenv("ZUANO_AGENT", "1")
	n := gw.count("POST /api/v1/recipes/rcp_copy:rebase")
	if _, err := runCommand(t, RecipesCmd(), "rebase", "rcp_copy", "--expected-version", "3"); exitCodeOf(err) != exitDenied || gw.count("POST /api/v1/recipes/rcp_copy:rebase") != n {
		t.Errorf("an agent rebased: exit %d", exitCodeOf(err))
	}
}

func TestRecipesSettingsSendsMineAndContributeAsBooleans(t *testing.T) {
	gw := a2aGateway(t, routeFns{
		"PUT /api/v1/org/recipe-settings": jsonReply(200, `{"serveRecipes":"all","mineOrgPrivate":true,"contributeCrossOrg":false,"contributionHeldBack":"zero_data_retention"}`),
	})
	out, err := runCommand(t, RecipesCmd(), "settings", "--mine", "on", "--contribute", "off")
	if err != nil || !strings.Contains(out, "mine: on") || !strings.Contains(out, "contribute: off") || !strings.Contains(out, "held back: zero data retention") {
		t.Fatalf("%v\n%s", err, out)
	}
	if b := gw.body("PUT /api/v1/org/recipe-settings", 0); b["mineOrgPrivate"] != true || b["contributeCrossOrg"] != false || len(b) != 2 {
		t.Errorf("body = %v", b)
	}
}

func TestRecipesCandidatesListsOrganisationAndPlatformProposals(t *testing.T) {
	a2aGateway(t, routeFns{
		"GET /api/v1/recipe-candidates":           jsonReply(200, `{"candidates":[{"id":"cand_1","goalTool":"gmail.send_email","title":"Send an email","useCase":"u","difficulty":{"level":"easy","reason":"r"},"primaryTools":[],"relatedTools":[],"steps":[{"order":1,"kind":"required","tool":"gmail.send_email","instruction":"i"}],"pitfalls":[],"support":{"segments":14,"callers":3},"windowEnd":"2026-11-01T00:00:00.000Z","status":"pending","recipeId":null}]}`),
		"GET /api/v1/platform/recipes/candidates": jsonReply(200, `{"candidates":[{"id":"cand_9","goalTool":"slack.post","title":"Post","useCase":"u","difficulty":{"level":"easy","reason":"r"},"primaryTools":[],"relatedTools":[],"steps":[],"pitfalls":[],"evidence":{"segmentsBucket":50,"orgsBucket":10},"contentHash":"h","windowEnd":"2026-11-01T00:00:00.000Z","status":"pending","editedBy":null,"reviewedBy":null,"recipeId":null}]}`),
	})
	out, err := runCommand(t, RecipesCmd(), "candidates", "list", "--status", "pending")
	if err != nil || !strings.Contains(out, "cand_1") || !strings.Contains(out, "14 sessions, 3 callers") {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = runCommand(t, RecipesCmd(), "candidates", "list", "--platform")
	if err != nil || !strings.Contains(out, "cand_9") || !strings.Contains(out, "50+ sessions, 10+ organisations") {
		t.Fatalf("%v\n%s", err, out)
	}
}
