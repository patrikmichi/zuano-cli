package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/spf13/cobra"
)

// narrowingGateway answers /api/integrations as the gateway's discovery
// contract for thousands of services describes it: tools=none sends services
// without tool arrays, service=<id> one service with its tools (404 when it
// is unknown), and the bare request the whole catalogue. honours=false is the
// gateway before that, which ignores both parameters.
type narrowingGateway struct {
	mu      sync.Mutex
	queries []string
	// page, when above zero, is how many services a list answer holds before it
	// names `next`; the cursor is the index of the next service.
	page int
}

func (g *narrowingGateway) serve(t *testing.T, honours bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/integrations" {
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		g.queries = append(g.queries, r.URL.RawQuery)
		g.mu.Unlock()
		all := integrationsFixture()
		services := all.Services
		if honours {
			q := r.URL.Query()
			switch {
			case q.Get("service") != "":
				var one []DiscoveryService
				for _, s := range services {
					if s.ID == q.Get("service") {
						one = append(one, s)
					}
				}
				if len(one) == 0 {
					jsonHandler(http.StatusNotFound, map[string]any{"ok": false, "error": "not_found"})(w, r)
					return
				}
				all.Service, all.Services = &one[0], nil
				jsonHandler(http.StatusOK, all)(w, r)
				return
			case q.Get("tools") == "none":
				stripped := make([]DiscoveryService, len(services))
				for i, s := range services {
					s.Tools = nil
					stripped[i] = s
				}
				services = stripped
			}
		}
		if g.page > 0 {
			from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
			if from > len(services) {
				jsonHandler(http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_cursor"})(w, r)
				return
			}
			to := min(from+g.page, len(services))
			if to < len(services) {
				all.Next = strconv.Itoa(to)
			}
			services = services[from:to]
		}
		all.Services = services
		jsonHandler(http.StatusOK, all)(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestServicesAsksForNoToolsAndStillPrintsWhatTheGatewayCounted(t *testing.T) {
	for _, honours := range []bool{true, false} {
		g := &narrowingGateway{}
		withAPIKeyGateway(t, g.serve(t, honours))
		out, err := runCommand(t, ServicesCmd(), "--no-status")
		if err != nil {
			t.Fatal(err)
		}
		if len(g.queries) != 1 || g.queries[0] != "tools=none" {
			t.Errorf("honours=%v: queries = %v, want one with tools=none", honours, g.queries)
		}
		if !strings.Contains(out, "clockify") || !strings.Contains(out, "2 tools") {
			t.Errorf("honours=%v:\n%s", honours, out)
		}
	}
}

func TestHelpToolsAsksForTheOneServiceByName(t *testing.T) {
	for _, honours := range []bool{true, false} {
		g := &narrowingGateway{}
		withAPIKeyGateway(t, g.serve(t, honours))
		out, err := runCommand(t, HelpToolsCmd(), "clockify")
		if err != nil || !strings.Contains(out, "list_workspaces") || strings.Contains(out, "list_repos") {
			t.Fatalf("honours=%v: %v\n%s", honours, err, out)
		}
		if len(g.queries) != 1 || g.queries[0] != "service=clockify" {
			t.Errorf("honours=%v: queries = %v", honours, g.queries)
		}
		if _, err := runCommand(t, HelpToolsCmd(), "nope"); err == nil || !strings.Contains(err.Error(), "unknown service: nope") {
			t.Errorf("honours=%v: unknown service: %v", honours, err)
		}
	}
}

func TestServiceCommandFetchesOnlyTheServiceTyped(t *testing.T) {
	for _, honours := range []bool{true, false} {
		g := &narrowingGateway{}
		withAPIKeyGateway(t, g.serve(t, honours))
		root := &cobra.Command{Use: "zuano"}
		if err := BuildServiceCommand(root, g.queries2URL(t), "clockify"); err != nil {
			t.Fatal(err)
		}
		if len(g.queries) != 1 || g.queries[0] != "service=clockify" {
			t.Errorf("honours=%v: queries = %v", honours, g.queries)
		}
		var names []string
		for _, c := range root.Commands() {
			names = append(names, c.Name())
			for _, sub := range c.Commands() {
				names = append(names, c.Name()+"."+sub.Name())
			}
		}
		if strings.Join(names, ",") != "clockify,clockify.list_workspaces,clockify.raw_tool" {
			t.Errorf("honours=%v: commands = %v", honours, names)
		}
	}
}

func (g *narrowingGateway) queries2URL(t *testing.T) string {
	t.Helper()
	u, err := url.Parse(strings.TrimSpace(os.Getenv("ZUANO_URL")))
	if err != nil {
		t.Fatal(err)
	}
	return u.String()
}

func TestServiceCommandOfAnUnknownServiceRegistersNothing(t *testing.T) {
	g := &narrowingGateway{}
	withAPIKeyGateway(t, g.serve(t, true))
	root := &cobra.Command{Use: "zuano"}
	if err := BuildServiceCommand(root, g.queries2URL(t), "nope"); err != nil || len(root.Commands()) != 0 {
		t.Errorf("err %v, commands %d", err, len(root.Commands()))
	}
	if err := BuildServiceCommand(root, g.queries2URL(t), "a/b"); err != nil || len(g.queries) != 1 {
		t.Errorf("a path-like word reached the gateway: err %v, queries %v", err, g.queries)
	}
}

// searchGateway answers tools/call on the aggregate endpoint as the gateway's
// search_tools does: lib/mcp-router/meta-tools.ts takes query, connectors,
// limit, catalog, market and include (recipes, skills), and answers the found
// tools, a total, and unconnected apps when asked.
func searchGateway(t *testing.T, calls *[]map[string]any, answer string) {
	t.Helper()
	searchGatewayWith(t, calls, answer, false)
}

// searchGatewayWith also serves GET /api/v1/tools/search when rest is set,
// checking each request against the gateway's OpenAPI document; without it the
// route is a 404, as on a gateway before the route.
func searchGatewayWith(t *testing.T, calls *[]map[string]any, answer string, rest bool) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/tools/search" {
			if !rest {
				http.NotFound(w, r)
				return
			}
			op, _, ok := loadOpenAPI(t).operationFor(http.MethodGet, r.URL.Path)
			if !ok {
				t.Fatal("GET /api/v1/tools/search is not in the gateway's OpenAPI document")
			}
			if problems := op.problems(r.URL.Query(), nil); len(problems) > 0 {
				t.Errorf("request: %v", problems)
			}
			q := r.URL.Query()
			args := map[string]any{"query": q.Get("q")}
			if v := q.Get("limit"); v != "" {
				n, _ := strconv.Atoi(v)
				args["limit"] = float64(n)
			}
			if v := q.Get("connectors"); v != "" {
				ids := []any{}
				for _, id := range strings.Split(v, ",") {
					ids = append(ids, id)
				}
				args["connectors"] = ids
			}
			if q.Get("catalog") == "true" {
				args["catalog"] = true
			}
			if v := q.Get("market"); v != "" {
				args["market"] = v
			}
			*calls = append(*calls, args)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
			return
		}
		if r.URL.Path != "/api/mcp" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var req struct {
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		if req.Method != "tools/call" {
			jsonHandler(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{}})(w, r)
			return
		}
		allowed := map[string]bool{"query": true, "connectors": true, "limit": true, "catalog": true, "market": true, "include": true, "queries": true}
		for k := range req.Params.Arguments {
			if !allowed[k] {
				t.Errorf("search_tools has no argument %q", k)
			}
		}
		if req.Params.Name != "search_tools" {
			t.Errorf("tool = %s", req.Params.Name)
		}
		*calls = append(*calls, req.Params.Arguments)
		jsonHandler(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": answer}}}})(w, r)
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
}

func TestSearchPrintsRankedToolsWithRisk(t *testing.T) {
	for _, rest := range []bool{true, false} {
		testSearchPrintsRankedToolsWithRisk(t, rest)
	}
}

func testSearchPrintsRankedToolsWithRisk(t *testing.T, rest bool) {
	var calls []map[string]any
	searchGatewayWith(t, &calls, `{"tools":[{"tool":"stripe.create_invoice","description":"Create an invoice","risk":"write","readOnly":false,"verified":true},{"tool":"fakturoid.create_invoice","description":"Vytvori fakturu","risk":"write","readOnly":false}],"total":7,"unconnected":[{"tool":"xero.create_invoice","app":"Xero","description":"Create","risk":"write"}],"unconnectedTotal":1}`, rest)
	out, err := runCommand(t, SearchCmd(), "create", "invoice", "--connectors", "stripe,fakturoid", "--limit", "5", "--catalog", "--market", "cz")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"stripe.create_invoice (verified)", "write", "fakturoid.create_invoice", "5 more match", "Not connected yet", "xero.create_invoice"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Index(out, "stripe.create_invoice") > strings.Index(out, "fakturoid.create_invoice") {
		t.Error("the gateway's ranking was reordered")
	}
	a := calls[0]
	conn, _ := a["connectors"].([]any)
	inc, _ := a["include"].([]any)
	if a["query"] != "create invoice" || len(conn) != 2 || a["limit"] != float64(5) || a["catalog"] != true || a["market"] != "cz" || len(inc) != 0 {
		t.Errorf("arguments = %v", a)
	}
}

func TestSearchNothingMatchedAndJSON(t *testing.T) {
	var calls []map[string]any
	searchGatewayWith(t, &calls, `{"tools":[],"total":0,"hint":"Nothing matched. If the app is missing from the catalog, ask for it with the request_app tool."}`, true)
	out, err := runCommand(t, SearchCmd(), "teleport")
	if err != nil || !strings.Contains(out, "Nothing matched.") || !strings.Contains(out, "request_app") {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := runCommand(t, SearchCmd(), "teleport", "--json"); err != nil || !strings.Contains(out, `"total":0`) {
		t.Errorf("--json: %v\n%s", err, out)
	}
	if _, err := runCommand(t, SearchCmd(), "x", "--with", "recipes,skills"); err != nil {
		t.Fatal(err)
	}
	if inc, _ := calls[len(calls)-1]["include"].([]any); len(inc) != 2 {
		t.Errorf("a search that asks for recipes and skills must use the search_tools tool, include = %v", inc)
	}
	for name, args := range map[string][]string{"limit 0": {"x", "--limit", "0"}, "limit 51": {"x", "--limit", "51"}, "market": {"x", "--market", "czech"}, "with": {"x", "--with", "tools"}} {
		if _, err := runCommand(t, SearchCmd(), args...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestSearchShowsRecipesAndSkillsWhenNoToolMatched(t *testing.T) {
	var calls []map[string]any
	searchGateway(t, &calls, `{"tools":[],"total":0,"recipes":[{"id":"rcp_1","title":"Send an email"}],"skills":[{"id":"res_2","name":"mail-triage"}],"query_id":"sq_1","hint":"Nothing matched."}`)
	out, err := runCommand(t, SearchCmd(), "email", "--with", "recipes,skills")
	if err != nil || !strings.Contains(out, "No tools matched.") || !strings.Contains(out, "Recipe rcp_1: Send an email") || !strings.Contains(out, "Skill res_2: mail-triage") || strings.Contains(out, "Nothing matched.") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A gateway for thousands of services sends no tools in the list: connectors
// reads the list without tools, and finds a service by a tool's name through
// the gateway's own search.
func TestConnectorsListsWithoutToolsAndFindsByToolNameThroughSearch(t *testing.T) {
	var queries, searched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/integrations":
			queries = append(queries, r.URL.RawQuery)
			all := integrationsFixture()
			for i := range all.Services {
				all.Services[i].Tools = nil
			}
			jsonHandler(http.StatusOK, all)(w, r)
		case "/api/mcp":
			var req struct {
				Method string `json:"method"`
				Params struct {
					Arguments map[string]any `json:"arguments"`
				} `json:"params"`
			}
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &req)
			if req.Method == "tools/call" {
				searched = append(searched, req.Params.Arguments["query"].(string))
			}
			jsonHandler(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"content": []map[string]string{{"type": "text", "text": `{"tools":[{"tool":"github.list_repos","description":"d","risk":"read","readOnly":true}],"total":1}`}}}})(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	out, err := runCommand(t, ConnectorsCmd(), "search", "list_repos")
	if err != nil || !strings.Contains(out, "github") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(queries) != 1 || queries[0] != "tools=none" || len(searched) != 1 || searched[0] != "list_repos" {
		t.Errorf("queries %v, searched %v", queries, searched)
	}
}

func TestGenerateAsksForEachNamedServiceOnly(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/integrations" {
			http.NotFound(w, r)
			return
		}
		queries = append(queries, r.URL.RawQuery)
		jsonHandler(http.StatusOK, map[string]any{"ok": true, "serviceCount": 1, "toolCount": 1, "services": []map[string]any{{"id": r.URL.Query().Get("service"), "name": "X", "accessible": true, "toolCount": 1, "tools": []map[string]any{{"name": "t", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}}}}}}}})(w, r)
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	out := t.TempDir() + "/types.ts"
	if o, err := runCommand(t, GenerateCmd(), "--services", "clockify,github", "--no-triggers", "--lang", "ts", "--out", out); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	if strings.Join(queries, ",") != "service=clockify,service=github" {
		t.Errorf("queries = %v", queries)
	}
}

func TestListsFollowNextUntilTheEnd(t *testing.T) {
	for _, query := range []string{"", "tools=none"} {
		g := &narrowingGateway{page: 1}
		withAPIKeyGateway(t, g.serve(t, true))
		var info *IntegrationsResponse
		var err error
		if query == "" {
			info, err = fetchIntegrations(testClient(t))
		} else {
			info, err = fetchServiceList(testClient(t))
		}
		if err != nil || info == nil {
			t.Fatalf("%q: %v", query, err)
		}
		want := len(integrationsFixture().Services)
		if len(info.Services) != want || info.Next != "" || len(g.queries) != want {
			t.Errorf("%q: %d services, next %q after %v, want all %d in %d requests", query, len(info.Services), info.Next, g.queries, want, want)
		}
		if len(g.queries) > 1 && !strings.Contains(g.queries[1], "cursor=1") {
			t.Errorf("%q: the second request was %q", query, g.queries[1])
		}
	}
}

func TestAServiceByNameIsOneObjectAndAnUnknownOneIsEmpty(t *testing.T) {
	g := &narrowingGateway{}
	withAPIKeyGateway(t, g.serve(t, true))
	info, err := fetchService(testClient(t), "clockify")
	if err != nil || len(info.Services) != 1 || info.Services[0].ID != "clockify" || len(info.Services[0].Tools) == 0 {
		t.Errorf("%+v, %v", info, err)
	}
	info, err = fetchService(testClient(t), "nope")
	if err != nil || len(info.Services) != 0 {
		t.Errorf("unknown: %+v, %v", info, err)
	}
}

func TestServiceWordsAmongAreFetchedOneByOne(t *testing.T) {
	g := &narrowingGateway{}
	withAPIKeyGateway(t, g.serve(t, true))
	root := &cobra.Command{Use: "zuano"}
	if err := BuildServiceCommandAmong(root, g.queries2URL(t), []string{"clockify", "mystery"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.queries, ",") != "tools=none,service=clockify" {
		t.Errorf("queries = %v", g.queries)
	}
}

func testClient(t *testing.T) *client.Client {
	t.Helper()
	c, err := approvalsClient("")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSearchUsesTheRestRouteAndReportsItsRefusals(t *testing.T) {
	status := http.StatusOK
	body := `{"tools":[{"tool":"github.list_repos","description":"d","risk":"read","readOnly":true,"alternatives":2}],"total":1}`
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/api/v1/tools/search" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	out, err := runCommand(t, SearchCmd(), "list", "repos")
	if err != nil || !strings.Contains(out, "github.list_repos") {
		t.Fatalf("%v\n%s", err, out)
	}
	status, body = http.StatusForbidden, `{"error":"forbidden","message":"Search tools with an API key or your own CLI login."}`
	if _, err := runCommand(t, SearchCmd(), "list", "repos"); err == nil || !strings.Contains(err.Error(), "Search tools with an API key") {
		t.Errorf("refusal: %v", err)
	}
	if len(paths) != 2 {
		t.Errorf("paths = %v", paths)
	}
}

func TestAListThatEndsBeforeItsLastPageSaysSo(t *testing.T) {
	for name, nextOf := range map[string]func(from int) string{
		"endless":         func(from int) string { return strconv.Itoa(from + 1) },
		"repeated cursor": func(int) string { return "same" },
	} {
		var requests int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
			jsonHandler(http.StatusOK, map[string]any{"ok": true, "serviceCount": 5000, "toolCount": 0, "next": nextOf(from), "services": []map[string]any{{"id": "svc" + strconv.Itoa(requests), "name": "S", "accessible": true}}})(w, r)
		}))
		withAPIKeyGateway(t, srv)
		var warned strings.Builder
		old := integrationsWarnings
		integrationsWarnings = &warned
		info, err := fetchServiceList(testClient(t))
		integrationsWarnings = old
		srv.Close()
		if err != nil || info == nil || info.Next == "" {
			t.Fatalf("%s: %+v, %v", name, info, err)
		}
		if !strings.Contains(warned.String(), "incomplete") || !strings.Contains(warned.String(), "of 5000") {
			t.Errorf("%s: no warning: %q", name, warned.String())
		}
		if name == "endless" && (requests != maxIntegrationPages || len(info.Services) != maxIntegrationPages) {
			t.Errorf("%d requests, %d services, want %d", requests, len(info.Services), maxIntegrationPages)
		}
		if name != "endless" && requests > 3 {
			t.Errorf("%s: %d requests", name, requests)
		}
	}
}

func TestACompleteListSaysNothing(t *testing.T) {
	g := &narrowingGateway{page: 1}
	withAPIKeyGateway(t, g.serve(t, true))
	var warned strings.Builder
	old := integrationsWarnings
	integrationsWarnings = &warned
	defer func() { integrationsWarnings = old }()
	if _, err := fetchServiceList(testClient(t)); err != nil || warned.Len() != 0 {
		t.Errorf("%v %q", err, warned.String())
	}
}

func TestSearchWithoutACredentialIsTheLoginError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jsonHandler(http.StatusUnauthorized, map[string]any{"error": "unauthorized"})(w, r)
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	if _, err := runCommand(t, SearchCmd(), "invoice"); err == nil || !errors.Is(err, errTokenRevoked) {
		t.Errorf("err = %v", err)
	}
}
