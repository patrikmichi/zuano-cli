package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// The fixtures below are the gateway's own shapes: BrowseCard and SourceChip in
// lib/catalog/browse.ts, catalogJson and appResultJson in
// lib/catalog-federation/present.ts, and the registry route's servers.
const (
	gmailCard = `{"key":"gmail","name":"Gmail","category":"communication","summary":"Read and send mail","sources":[` +
		`{"source":"native","label":"Gmail (built in)","ref":"gmail","state":"installed","action":"open","toolCount":24,"riskCounts":{"read":10,"write":8,"destructive":2,"outward":4},"setupUrl":"/admin/services"},` +
		`{"source":"composio","label":"Composio Gmail","ref":"gmail","state":"available","action":"setup","toolCount":40,"riskCounts":{"read":20,"write":10,"destructive":5,"outward":5},"setupUrl":"/admin/catalog"}],"preferred":"native","showAll":false}`
)

func TestCatalogSearchAndShow(t *testing.T) {
	gw := a2aGateway(t, routeFns{
		"GET /api/v1/catalog/browse":         jsonReply(200, `{"cards":[`+gmailCard+`,{"key":"gh","name":"GitHub","sources":[{"source":"registry","label":"GitHub MCP","ref":"x","state":"available","action":"setup","toolCount":3,"riskCounts":{},"setupUrl":"/"}],"preferred":null,"showAll":false}],"total":2,"next_cursor":"n","facets":{"categories":{"communication":1}}}`),
		"GET /api/v1/catalog/services/gmail": jsonReply(200, `{"service":`+gmailCard+`}`),
	})
	out, err := runCommand(t, CatalogCmd(), "search", "mail", "--source", "native", "--cursor", "c0")
	if err != nil || !strings.Contains(out, "native, composio") || !strings.Contains(out, "More: --cursor n") || !strings.Contains(out, "GitHub") {
		t.Fatalf("search: %v\n%s", err, out)
	}
	if out, err := runCommand(t, CatalogCmd(), "search", "mail", "--json"); err != nil || !strings.Contains(out, `"cards"`) {
		t.Errorf("--json: %v", err)
	}
	if _, err := runCommand(t, CatalogCmd(), "search", "x", "--source", "cloud"); err == nil {
		t.Error("an unknown source")
	}
	out, err = runCommand(t, CatalogCmd(), "show", "gmail")
	if err != nil || !strings.Contains(out, "Gmail (gmail)") || !strings.Contains(out, " * native") || !strings.Contains(out, "Composio Gmail") || !strings.Contains(out, "available") || !strings.Contains(out, "preferred source") {
		t.Errorf("show: %v\n%s", err, out)
	}
	if _, err := runCommand(t, CatalogCmd(), "show", "a/b"); err == nil {
		t.Error("a path as the service")
	}
	if n := gw.count("GET /api/v1/catalog/browse"); n != 2 {
		t.Errorf("browse requests = %d", n)
	}
}

const fedCatalogJSON = `{"id":"fed_1","vendor":"composio","credential_mode":"per_user","status":"active","settings":{},"last_verified_at":"2026-12-01T00:00:00Z","error_code":null,"created_at":"2026-11-01T00:00:00Z","shared_note":null,"cost_note":"Composio bills the calls.","apps":[{"vendor_app":"gmail","upstream_id":"up_1","enabled":true,"canonical_service":"gmail"},{"vendor_app":"slack","upstream_id":null,"enabled":false,"canonical_service":null}]}`

func TestCatalogFederated(t *testing.T) {
	secret := fakeSecret("vendor")
	gw := a2aGateway(t, routeFns{
		"GET /api/v1/catalog/federated":              jsonReply(200, `{"catalogs":[`+fedCatalogJSON+`]}`),
		"GET /api/v1/catalog/federated/fed_1":        jsonReply(200, `{"catalog":`+fedCatalogJSON+`}`),
		"POST /api/v1/catalog/federated":             jsonReply(201, `{"catalog":{"id":"fed_2","vendor":"composio","credential_mode":"per_user","status":"active","settings":{},"last_verified_at":null,"error_code":null,"created_at":"x","shared_note":null,"cost_note":null,"apps":[]}}`),
		"POST /api/v1/catalog/federated/fed_1/apps":  jsonReply(200, `{"apps":[{"vendor_app":"gmail","status":"enabled","upstream_id":"up_1","code":null,"message":null,"discovery":null},{"vendor_app":"slack","status":"failed","upstream_id":null,"code":"not_in_catalog","message":"Slack is not in this catalog.","discovery":null}]}`),
		"POST /api/v1/catalog/federated/fed_9/apps":  jsonReply(422, `{"apps":[{"vendor_app":"x","status":"failed","upstream_id":null,"code":"auth_required","message":"Connect the app first.","discovery":null}]}`),
		"GET /api/v1/catalog/federated/fed_1/review": jsonReply(200, `{"counts":{"total":40,"by_risk":{},"by_source":{},"needs_review":3,"executors":0,"pending":30,"pinned":10},"items":[],"next_cursor":null}`),
	})
	if out, err := runCommand(t, CatalogCmd(), "federated", "list"); err != nil || !strings.Contains(out, "fed_1  composio  per_user     active  1") {
		t.Errorf("list: %v\n%s", err, out)
	}
	if out, err := runCommand(t, CatalogCmd(), "federated", "show", "fed_1"); err != nil || !strings.Contains(out, "gmail") || !strings.Contains(out, "per_user") || !strings.Contains(out, "Composio bills the calls.") || !strings.Contains(out, "off") {
		t.Errorf("show: %v\n%s", err, out)
	}
	out, err := runWithStdin(t, CatalogCmd(), `{"api_key":"`+secret+`"}`, "federated", "add", "composio", "--credential-stdin", "--per-user")
	if err != nil || strings.Contains(out, secret) || !strings.Contains(out, "Added composio as fed_2") {
		t.Fatalf("add: %v\n%s", err, out)
	}
	b := gw.body("POST /api/v1/catalog/federated", 0)
	if b["vendor"] != "composio" || b["credential_mode"] != "per_user" || b["credentials"].(map[string]any)["api_key"] != secret || len(b) != 3 {
		t.Errorf("add body = %v", b)
	}
	if _, err := runWithStdin(t, CatalogCmd(), `{"k":"v"}`, "federated", "add", "composio"); err == nil {
		t.Error("add without a way to give the credential")
	}
	if _, err := runWithStdin(t, CatalogCmd(), `{"k":"v"}`, "federated", "add", "hubspot", "--credential-stdin"); err == nil {
		t.Error("a vendor the gateway does not know")
	}
	out, err = runCommand(t, CatalogCmd(), "federated", "enable", "fed_1", "gmail", "slack")
	if err != nil || !strings.Contains(out, "gmail") || !strings.Contains(out, "Slack is not in this catalog.") || !strings.Contains(out, "Enabled 1 app(s)") {
		t.Errorf("enable: %v\n%s", err, out)
	}
	if apps := gw.body("POST /api/v1/catalog/federated/fed_1/apps", 0)["apps"].([]any); len(apps) != 2 || apps[0].(map[string]any)["vendor_app"] != "gmail" {
		t.Errorf("enable body = %v", gw.body("POST /api/v1/catalog/federated/fed_1/apps", 0))
	}
	out, err = runCommand(t, CatalogCmd(), "federated", "enable", "fed_9", "x")
	if err == nil || !strings.Contains(out, "Connect the app first.") {
		t.Errorf("an enable that fails for every app: %v\n%s", err, out)
	}
	stubBrowserWith(t, nil)
	if out, err := runCommand(t, CatalogCmd(), "federated", "review", "fed_1", "--no-browser"); err != nil || !strings.Contains(out, "/catalog/federated/fed_1") || !strings.Contains(out, "40 tool(s): 30 pending, 10 pinned, 3 need a closer look.") {
		t.Errorf("review: %v\n%s", err, out)
	}
	t.Setenv("ZUANO_AGENT", "1")
	if _, err := runWithStdin(t, CatalogCmd(), `{"k":"v"}`, "federated", "add", "composio", "--credential-stdin"); exitCodeOf(err) != exitDenied {
		t.Errorf("an agent adding a catalog: exit %d", exitCodeOf(err))
	}
	if _, err := runCommand(t, CatalogCmd(), "federated", "review", "fed_1"); err == nil {
		t.Error("an agent reviewing")
	}
	if gw.count("POST /api/v1/catalog/federated") != 1 {
		t.Error("an agent's add reached the gateway")
	}
}

const registryListing = `{"servers":[` +
	`{"source_id":"official","name":"io.acme/files","version":"1.2.0","status":"active","title":"Files","description":"Files","namespace_kind":"reverse_dns","remotes":1,"installable_remotes":1,"packages":[{"registry_type":"npm","identifier":"@acme/files-mcp","version":"1.2.0"}]},` +
	`{"source_id":"official","name":"io.acme/files","version":"1.1.0","status":"active","title":"Files","description":"Files","namespace_kind":"reverse_dns","remotes":0,"installable_remotes":0,"packages":[{"registry_type":"pypi","identifier":"acme-files","version":"1.1.0"}]}],"next_cursor":"n"}`

func TestCatalogRegistry(t *testing.T) {
	gw := a2aGateway(t, routeFns{
		"GET /api/v1/catalog/registry":          jsonReply(200, registryListing),
		"POST /api/v1/catalog/registry/install": jsonReply(201, `{"kind":"remote","version":"1.2.0","upstream_id":"up_1","slug":"files","job_id":null}`),
	})
	if out, err := runCommand(t, CatalogCmd(), "registry", "search", "files", "--source", "official", "--cursor", "c"); err != nil || !strings.Contains(out, "io.acme/files") || !strings.Contains(out, "More: --cursor n") {
		t.Errorf("search: %v\n%s", err, out)
	}
	out, err := runCommand(t, CatalogCmd(), "registry", "show", "io.acme/files")
	if err != nil || !strings.Contains(out, "package  npm @acme/files-mcp") || !strings.Contains(out, "remote   1 (1 installable here)") || !strings.Contains(out, "1.1.0") {
		t.Errorf("show: %v\n%s", err, out)
	}
	out, err = runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files@1.2.0", "--remote")
	if err != nil || !strings.Contains(out, "Installed io.acme/files 1.2.0 as files (remote)") {
		t.Fatalf("install: %v\n%s", err, out)
	}
	b := gw.body("POST /api/v1/catalog/registry/install", 0)
	if b["name"] != "io.acme/files" || b["version"] != "1.2.0" || b["via"] != "remote" || b["source_id"] != "official" || len(b) != 4 {
		t.Errorf("install body = %v", b)
	}
	if _, err := runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files@1.1.0", "--package"); err != nil || gw.body("POST /api/v1/catalog/registry/install", 1)["via"] != "package" {
		t.Errorf("package install: %v", err)
	}
	if _, err := runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files@1.2.0"); err != nil || gw.body("POST /api/v1/catalog/registry/install", 2)["via"] != "remote" {
		t.Errorf("an entry with an installable remote installs the remote by default: %v", err)
	}
	if _, err := runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files", "--remote", "--package"); err == nil {
		t.Error("--remote with --package")
	}
	if _, err := runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files@9.9.9"); err == nil {
		t.Error("a version the registry lacks")
	}

	out, err = runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files", "--wrap")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"zuano mcp wrap --upstream files -- npx -y @acme/files-mcp@1.2.0", "zuano mcp install files --command npx --arg -y --arg @acme/files-mcp@1.2.0 --firewall"} {
		if !strings.Contains(out, want) {
			t.Errorf("wrap output lacks %q:\n%s", want, out)
		}
	}
	if gw.count("POST /api/v1/catalog/registry/install") != 3 {
		t.Error("--wrap installed on the gateway")
	}
	out, err = runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files@1.1.0", "--wrap")
	if err != nil || !strings.Contains(out, "uvx acme-files==1.1.0") {
		t.Errorf("pypi wrap: %v\n%s", err, out)
	}
	t.Setenv("ZUANO_AGENT", "1")
	if _, err := runCommand(t, CatalogCmd(), "registry", "install", "io.acme/files"); exitCodeOf(err) != exitDenied {
		t.Errorf("an agent installing: exit %d", exitCodeOf(err))
	}
}

func TestRegistryInstallThatTheGatewayCannotHostSaysHowToRunItHere(t *testing.T) {
	a2aGateway(t, routeFns{
		"GET /api/v1/catalog/registry":          jsonReply(200, `{"servers":[{"source_id":"official","name":"acme/py","version":"1.0.0","status":"active","title":"","description":"","namespace_kind":null,"remotes":0,"installable_remotes":0,"packages":[{"registry_type":"pypi","identifier":"acme-py","version":"1.0.0"}]}],"next_cursor":null}`),
		"POST /api/v1/catalog/registry/install": jsonReply(200, `{"kind":"wrap","reason":"Only npm packages can be hosted; run this one on your own machine.","wrap":{"command":"uvx","args":["acme-py==1.0.0"],"version":"1.0.0","note":"Runs what was listed."}}`),
	})
	out, err := runCommand(t, CatalogCmd(), "registry", "install", "acme/py")
	if err != nil || !strings.Contains(out, "cannot run on the gateway") || !strings.Contains(out, "mcp wrap --upstream py -- uvx acme-py==1.0.0") || !strings.Contains(out, "Runs what was listed.") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestWrapCommandRefusesWhatCannotBeQuotedSafely(t *testing.T) {
	for _, tc := range []struct {
		typ, id, ver string
		want         string
	}{
		{"npm", "@a/b", "1.0.0", "npx -y @a/b@1.0.0"},
		{"npm", "left-pad", "", "npx -y left-pad"},
		{"pypi", "acme-files", "2.0", "uvx acme-files==2.0"},
		{"oci", "ghcr.io/acme/files", "1.0", "docker run -i --rm ghcr.io/acme/files:1.0"},
	} {
		argv, err := wrapCommand(tc.typ, tc.id, tc.ver)
		if err != nil || strings.Join(argv, " ") != tc.want {
			t.Errorf("%v: %v %v", tc, argv, err)
		}
	}
	for _, bad := range [][3]string{{"npm", "a; rm -rf ~", "1"}, {"npm", "a", "1 && x"}, {"npm", "$(x)", ""}, {"nuget", "a", "1"}, {"npm", "a`b`", ""}} {
		if _, err := wrapCommand(bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestRegistryWrapOfARemoteOnlyServer(t *testing.T) {
	a2aGateway(t, routeFns{"GET /api/v1/catalog/registry": jsonReply(200, `{"servers":[{"source_id":"official","name":"acme/remote","version":"1.0.0","status":"active","title":"","description":"","namespace_kind":null,"remotes":1,"installable_remotes":1,"packages":[]},{"source_id":"official","name":"acme/bad","version":"1.0.0","status":"active","title":"","description":"","namespace_kind":null,"remotes":0,"installable_remotes":0,"packages":[{"registry_type":"npm","identifier":"x y","version":"1.0.0"}]}],"next_cursor":null}`)})
	if _, err := runCommand(t, CatalogCmd(), "registry", "install", "acme/remote", "--wrap"); err == nil || !strings.Contains(err.Error(), "install acme/remote --remote") {
		t.Errorf("remote: %v", err)
	}
	if _, err := runCommand(t, CatalogCmd(), "registry", "install", "acme/bad", "--wrap"); err == nil {
		t.Error("a server with nothing safe to print")
	}
}

func TestCatalogReferenceDocumentsEveryCommandAndFlag(t *testing.T) {
	doc := filepath.Join("..", "..", "docs", "reference", "catalog.md")
	assertDocumented(t, CatalogCmd(), "zuano catalog", doc)
	custom := &cobra.Command{Use: "connectors"}
	custom.AddCommand(connectorsImportCmd(), connectorsListCmd(), connectorsShowCmd(), connectorsVersionsCmd(), connectorsPublishCmd(), connectorsDisableCmd(), connectorsExportCmd())
	assertDocumented(t, custom, "zuano connectors", doc)
}
