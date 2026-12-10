package cli

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const petstore = `{"openapi":"3.0.3","info":{"title":"Pets","version":"1"},"paths":{"/pets":{"get":{"operationId":"listPets"}}}}`

func writeSpec(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The fixtures are the shapes of the gateway's own routes: the import answer in
// app/api/v1/connectors/import, the draft answer in lib/custom-connectors/api.ts
// (startDraft) and lib/custom-connectors/import-service.ts.
const importReply = `{"format":"openapi3","title":"Pets API","spec_hash":"h","servers":["https://pets.example"],"auth":{"kind":"api_key"},"operations":[` +
	`{"selector":"GET /pets","tool":"list_pets","method":"get","path":"/pets","summary":"List pets","risk":"read","reasons":[],"read_candidate":true,"flagged":false,"suggested":true},` +
	`{"selector":"DELETE /pets/{id}","tool":"delete_pet","method":"delete","path":"/pets/{id}","summary":"Delete a pet","risk":"destructive","reasons":["deletes"],"read_candidate":false,"flagged":false,"suggested":false}],"warnings":["2 operations have no summary"]}`

const draftReply = `{"slug":"pets","service":"custom-pets","version":2,"summary":{"tools":1,"risk":{"read":1,"write":0,"destructive":0,"outward":0},"auth":"api_key","credentialFields":[]},"warnings":["no description"]}`

func importGateway(t *testing.T) *packServer {
	return a2aGateway(t, routeFns{
		"POST /api/v1/connectors/import":              jsonReply(200, importReply),
		"POST /api/v1/connectors/drafts":              jsonReply(201, draftReply),
		"GET /api/v1/connectors/drafts/pets/preview":  jsonReply(200, `{"version":2,"requests":[]}`),
		"POST /api/v1/connectors/drafts/pets/publish": jsonReply(200, `{"slug":"pets","service":"custom-pets","version":2,"previous":null,"tools":1,"risk":{"read":1},"diff":null}`),
	})
}

func TestConnectorsImportList(t *testing.T) {
	gw := importGateway(t)
	out, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "petstore.json", petstore), "--list")
	if err != nil {
		t.Fatalf("import --list: %v\n%s", err, out)
	}
	for _, want := range []string{"Pets API from openapi3: 2 operation(s)", "GET /pets", "DELETE /pets/{id}", "destructive", "(suggested) List pets", "warning: 2 operations have no summary"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	b := gw.body("POST /api/v1/connectors/import", 0)
	if !strings.Contains(b["text"].(string), "listPets") || b["url"] != nil || len(b) != 1 {
		t.Errorf("body = %v", b)
	}
	if gw.count("POST /api/v1/connectors/drafts") != 0 {
		t.Error("--list made a draft")
	}
	if out, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "p.json", petstore), "--list", "--json"); err != nil || !strings.Contains(out, `"spec_hash"`) {
		t.Errorf("--json: %v", err)
	}
}

func TestConnectorsImportSelectsPreviewsAndPublishes(t *testing.T) {
	gw := importGateway(t)
	out, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "p.yaml", "openapi: 3.0.3\npaths: {}\n"), "--ops", "GET /pets", "--slug", "pets", "--risk", "list_pets=write:it logs the caller")
	if err != nil || !strings.Contains(out, "Draft pets version 2: 1 tool(s), auth api_key") || !strings.Contains(out, "write (set by you)") || !strings.Contains(out, "Nothing is published yet") || !strings.Contains(out, "warning: no description") {
		t.Fatalf("import: %v\n%s", err, out)
	}
	d := gw.body("POST /api/v1/connectors/drafts", 0)
	ro := d["riskOverrides"].(map[string]any)["list_pets"].(map[string]any)
	if d["slug"] != "pets" || d["selection"].([]any)[0] != "GET /pets" || ro["risk"] != "write" || ro["reason"] != "it logs the caller" || d["source"].(map[string]any)["text"] == nil || len(d) != 4 {
		t.Errorf("draft = %v", d)
	}
	if gw.count("POST /api/v1/connectors/drafts/pets/publish") != 0 {
		t.Error("published without --publish")
	}
	out, err = runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "p.json", petstore), "--suggest", "--publish")
	if err != nil || !strings.Contains(out, "Published pets version 2") {
		t.Fatalf("publish: %v\n%s", err, out)
	}
	d = gw.body("POST /api/v1/connectors/drafts", 1)
	if d["slug"] != "pets-api" || len(d["selection"].([]any)) != 1 || d["selection"].([]any)[0] != "GET /pets" {
		t.Errorf("the suggested operations and a slug from the title: %v", d)
	}
	if pub := gw.body("POST /api/v1/connectors/drafts/pets/publish", 0); pub["version"] != 2.0 {
		t.Errorf("publish body = %v", pub)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "p.json", petstore), "--ops", "GET /nothing"); err == nil || !strings.Contains(err.Error(), "no operation") {
		t.Errorf("an operation the description lacks: %v", err)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "p.json", petstore), "--ops", "GET /pets", "--auth-config", "ac_1"); err == nil {
		t.Error("--auth-config was accepted: the flag is gone")
	}
}

func TestConnectorsImportFromAURLIsFetchedByTheGateway(t *testing.T) {
	gw := importGateway(t)
	if _, err := runCommand(t, ConnectorsCmd(), "import", "https://api.example.com/openapi.json", "--list", "--format", "openapi3"); err != nil {
		t.Fatal(err)
	}
	b := gw.body("POST /api/v1/connectors/import", 0)
	if b["url"] != "https://api.example.com/openapi.json" || b["text"] != nil || len(b) != 1 {
		t.Errorf("body = %v", b)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "import", "https://user:pw@api.example.com/x", "--list"); err == nil {
		t.Error("a URL with credentials")
	}
}

func TestConnectorsImportExitCodes(t *testing.T) {
	gw := importGateway(t)
	cases := []struct {
		name string
		file string
		args []string
		want int
	}{
		{"invalid file", writeSpec(t, "a.txt", "hello"), []string{"--list"}, exitSpecInvalid},
		{"unsupported file", writeSpec(t, "a.xml", `<?xml version="1.0"?><definitions/>`), []string{"--list"}, exitSpecUnsupported},
		{"format mismatch", writeSpec(t, "a.json", petstore), []string{"--list", "--format", "postman"}, exitSpecInvalid},
		{"nothing chosen", writeSpec(t, "a.json", petstore), nil, 1},
		{"bad format", writeSpec(t, "a.json", petstore), []string{"--list", "--format", "raml"}, 1},
		{"bad risk", writeSpec(t, "a.json", petstore), []string{"--ops", "a", "--risk", "a=bad:a long enough reason"}, 1},
		{"risk without a reason", writeSpec(t, "a.json", petstore), []string{"--ops", "a", "--risk", "a=read:short"}, 1},
		{"publish with list", writeSpec(t, "a.json", petstore), []string{"--list", "--publish"}, 1},
		{"missing file", filepath.Join(t.TempDir(), "none.json"), []string{"--list"}, 1},
	}
	for _, tc := range cases {
		_, err := runCommand(t, ConnectorsCmd(), append([]string{"import", tc.file}, tc.args...)...)
		if exitCodeOf(err) != tc.want {
			t.Errorf("%s: exit %d (%v), want %d", tc.name, exitCodeOf(err), err, tc.want)
		}
	}
	if gw.count("POST /api/v1/connectors/import") != 0 {
		t.Error("a bad file reached the gateway")
	}
	big := writeSpec(t, "big.json", `{"openapi":"3.0.0","x":"`+strings.Repeat("a", 8<<20)+`"}`)
	if _, err := runCommand(t, ConnectorsCmd(), "import", big, "--list"); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a large file: %v", err)
	}

	for code, want := range map[string]int{"spec_invalid": exitSpecInvalid, "spec_unsupported": exitSpecUnsupported, "connector_slug_taken": exitConnectorClash, "connector_version_conflict": exitConnectorClash, "quality_gate_failed": exitQualityGate} {
		code := code
		gw.replace(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(422)
			_, _ = w.Write([]byte(`{"error":"` + code + `","message":"refused"}`))
		})
		if _, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "a.json", petstore), "--list"); exitCodeOf(err) != want {
			t.Errorf("%s: exit %d, want %d", code, exitCodeOf(err), want)
		}
	}
}

func TestConnectorsImportQualityGateAndAgents(t *testing.T) {
	gw := a2aGateway(t, routeFns{
		"POST /api/v1/connectors/import":              jsonReply(200, importReply),
		"POST /api/v1/connectors/drafts":              jsonReply(201, draftReply),
		"GET /api/v1/connectors/drafts/pets/preview":  jsonReply(422, `{"error":"quality_gate_failed","message":"The connector does not pass the quality gate.","issues":[{"message":"no tool has a description"}]}`),
		"POST /api/v1/connectors/drafts/pets/publish": jsonReply(200, `{}`),
	})
	_, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "a.json", petstore), "--suggest", "--publish")
	if exitCodeOf(err) != exitQualityGate || gw.count("POST /api/v1/connectors/drafts/pets/publish") != 0 {
		t.Errorf("quality gate: exit %d (%v)", exitCodeOf(err), err)
	}
	t.Setenv("ZUANO_AGENT", "1")
	if _, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "a.json", petstore), "--suggest", "--publish"); exitCodeOf(err) != exitDenied || !strings.Contains(err.Error(), "agent_not_allowed") {
		t.Errorf("an agent publishing: exit %d (%v)", exitCodeOf(err), err)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "publish", "pets"); exitCodeOf(err) != exitDenied {
		t.Errorf("an agent publishing by slug: exit %d", exitCodeOf(err))
	}
	// An agent may still make a draft; it just cannot publish it.
	if _, err := runCommand(t, ConnectorsCmd(), "import", writeSpec(t, "a.json", petstore), "--list"); err != nil {
		t.Errorf("an agent listing operations: %v", err)
	}
}

func TestCustomConnectorCommands(t *testing.T) {
	gw := a2aGateway(t, routeFns{
		"GET /api/v1/connectors/drafts":               jsonReply(200, `{"connectors":[{"slug":"pets","service":"custom-pets","status":"published","current_version":2,"spec":{"kind":"url","url":"https://pets.example/openapi.json"},"watch":false,"created_at":"2026-10-01","updated_at":"2026-10-15"}],"next_cursor":"c2"}`),
		"GET /api/v1/connectors/drafts/pets":          jsonReply(200, `{"connector":{"slug":"pets","service":"custom-pets","status":"published","current_version":2,"spec":{"kind":"url","url":null},"watch":false,"created_at":"x","updated_at":"y"},"latest":{"version":3,"state":"draft","definition_hash":"h","selection":["GET /pets","GET /pets/{id}"],"risk_overrides":{"list_pets":{"risk":"write","reason":"logs the caller"}},"warnings":["thin"],"created_at":"x","published_by":null,"published_at":null}}`),
		"GET /api/v1/connectors/drafts/pets/versions": jsonReply(200, `{"current_version":2,"versions":[{"version":3,"state":"draft","definition_hash":"h","selection":[],"risk_overrides":{},"warnings":[],"created_at":"2026-10-16","published_by":null,"published_at":null},{"version":2,"state":"published","definition_hash":"h","selection":[],"risk_overrides":{},"warnings":[],"created_at":"2026-10-15","published_by":"patrik","published_at":"2026-10-15"}]}`),
		"PUT /api/v1/connectors/drafts/pets/status":   jsonReply(200, `{"connector":{"slug":"pets","service":"custom-pets","status":"disabled","current_version":2,"spec":{"kind":"url","url":null},"watch":false,"created_at":"x","updated_at":"y"}}`),
		"POST /api/v1/connectors/drafts/pets/publish": jsonReply(200, `{"slug":"pets","service":"custom-pets","version":3,"previous":2,"tools":5,"risk":{"read":5},"diff":null}`),
	})
	if out, err := runCommand(t, ConnectorsCmd(), "list", "--cursor", "c1"); err != nil || !strings.Contains(out, "pets  custom-pets  v2") || !strings.Contains(out, "More: --cursor c2") {
		t.Errorf("list: %v\n%s", err, out)
	}
	if out, err := runCommand(t, ConnectorsCmd(), "show", "pets"); err != nil || !strings.Contains(out, "pets (custom-pets) published, published v2") || !strings.Contains(out, "Newest version v3 (draft): 2 operation(s) selected, 1 risk override(s)") || !strings.Contains(out, "warning: thin") {
		t.Errorf("show: %v\n%s", err, out)
	}
	if out, err := runCommand(t, ConnectorsCmd(), "versions", "pets"); err != nil || !strings.Contains(out, "published (live)") || !strings.Contains(out, "patrik") || !strings.Contains(out, "draft") {
		t.Errorf("versions: %v\n%s", err, out)
	}
	if out, err := runCommand(t, ConnectorsCmd(), "publish", "pets"); err != nil || !strings.Contains(out, "Published pets version 3 (5 tool(s))") {
		t.Errorf("publish: %v\n%s", err, out)
	}
	if b := gw.body("POST /api/v1/connectors/drafts/pets/publish", 0); len(b) != 0 {
		t.Errorf("publish body = %v", b)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "publish", "pets", "--version", "5"); err != nil || gw.body("POST /api/v1/connectors/drafts/pets/publish", 1)["version"] != 5.0 {
		t.Errorf("publish --version: %v", err)
	}
	if _, err := runCommand(t, ConnectorsCmd(), "disable", "pets"); err == nil {
		t.Error("disable without --yes")
	}
	if out, err := runCommand(t, ConnectorsCmd(), "disable", "pets", "--yes"); err != nil || !strings.Contains(out, "Disabled pets") {
		t.Errorf("disable: %v", err)
	}
	if b := gw.body("PUT /api/v1/connectors/drafts/pets/status", 0); b["enabled"] != false || len(b) != 1 {
		t.Errorf("disable body = %v", b)
	}
	for _, args := range [][]string{{"show", "a/b"}, {"versions", "a?b"}, {"disable", "a:b", "-y"}, {"export", "../x"}, {"publish", "a b"}} {
		if _, err := runCommand(t, ConnectorsCmd(), args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestConnectorExportPrintsTheDefinitionAndSaysWhatWasLeftOut(t *testing.T) {
	var query string
	gw := a2aGateway(t, routeFns{
		"GET /api/v1/connectors/drafts/pets/export": func(_ *packServer, w http.ResponseWriter, r *http.Request) {
			query = r.URL.RawQuery
			jsonReply(200, `{"connector":{"slug":"pets","service":"custom-pets","status":"published","current_version":2,"spec":{"kind":"openapi","url":null},"watch":false,"created_at":"2026-11-01T00:00:00.000Z","updated_at":"2026-11-02T00:00:00.000Z"},"version":{"version":2,"state":"published","definition_hash":"h","selection":[],"risk_overrides":{},"warnings":[],"created_at":"2026-11-01T00:00:00.000Z","published_by":null,"published_at":null},"definition":{"tools":[]},"redacted":[{"path":"definition.headers.Authorization","reason":"credential_header"}]}`)(nil, w, r)
		},
	})
	_ = gw
	cmd := ConnectorsCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"export", "pets", "--version", "2"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if query != "version=2" || !strings.Contains(out.String(), `"definition"`) || !strings.Contains(errOut.String(), "left out definition.headers.Authorization (credential_header)") {
		t.Errorf("query %q\nout %s\nerr %s", query, out.String(), errOut.String())
	}
	if _, err := runCommand(t, ConnectorsCmd(), "export", "pets", "--version", "0"); err == nil {
		t.Error("version 0 accepted")
	}
}
