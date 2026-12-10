package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type gatewayRoute struct {
	method  string
	path    string
	pattern *regexp.Regexp
}

// gatewayRoutes is every method and path the gateway's API tree serves, one
// "METHOD /path" per line, where {} is one path segment and {*} the rest.
func gatewayRoutes(t *testing.T) []gatewayRoute {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "contracts", "gateway-routes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var routes []gatewayRoute
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		method, path, _ := strings.Cut(line, " ")
		expr := regexp.QuoteMeta(path)
		expr = strings.ReplaceAll(expr, `\{\*\}`, `.+`)
		expr = strings.ReplaceAll(expr, `\{\}`, `[^/]+`)
		routes = append(routes, gatewayRoute{method, path, regexp.MustCompile("^" + expr + "$")})
	}
	return routes
}

// unservedHits are the "METHOD /path" hits the route table has no route for.
// A path ending in a ":verb" (:rebase, :promote, :accept) is one dynamic route
// in the table, so the verb itself is checked against the OpenAPI document.
func unservedHits(routes []gatewayRoute, doc openAPIDocument, hits []string) []string {
	var missing []string
	for _, hit := range hits {
		method, path, _ := strings.Cut(hit, " ")
		if strings.Contains(path[strings.LastIndex(path, "/")+1:], ":") {
			if _, _, ok := doc.operationFor(method, path); !ok {
				missing = append(missing, hit)
				continue
			}
		}
		served := false
		for _, r := range routes {
			if r.method == method && r.pattern.MatchString(path) {
				served = true
				break
			}
		}
		if !served {
			missing = append(missing, hit)
		}
	}
	sort.Strings(missing)
	return missing
}

// requireServedByGateway fails for every request the CLI made that the
// gateway has no route for.
func requireServedByGateway(t *testing.T, ps *packServer) {
	t.Helper()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	hits := make([]string, 0, len(ps.hits))
	for hit := range ps.hits {
		hits = append(hits, hit)
	}
	missing := unservedHits(gatewayRoutes(t), loadOpenAPI(t), hits)
	if len(missing) > 0 {
		t.Errorf("the gateway serves no route for: %s", strings.Join(missing, ", "))
	}
	if len(ps.hits) == 0 {
		t.Error("the command made no request")
	}
}

func TestGatewayRouteTableMatchesRoutesTheCLIDependsOn(t *testing.T) {
	routes := gatewayRoutes(t)
	for _, want := range []string{"GET /api/v1/billing/usage", "GET /api/cli/sync/assignments", "POST /api/cli/token", "POST /api/cli/refresh", "GET /api/integrations", "POST /api/clockify/mcp"} {
		method, path, _ := strings.Cut(want, " ")
		found := false
		for _, r := range routes {
			found = found || (r.method == method && r.pattern.MatchString(path))
		}
		if !found {
			t.Errorf("the route table has no %s", want)
		}
	}
	// The gateway answers an unknown address under /api with a JSON 404; the
	// table must not list that catch-all, or every made-up route would pass.
	for _, gone := range []string{"GET /api/marketplace/manifest", "GET /api/marketplace/plugin/a/b", "GET /api/org/usage", "GET /api/made-up", "POST /api/made-up/route", "GET /api/me/nothing-here"} {
		method, path, _ := strings.Cut(gone, " ")
		for _, r := range routes {
			if r.method == method && r.pattern.MatchString(path) {
				t.Errorf("the route table serves %s", gone)
			}
		}
	}
}

func TestRouteGuardFailsForARouteTheGatewayDoesNotServe(t *testing.T) {
	routes := gatewayRoutes(t)
	made := []string{"GET /api/v1/made-up-route", "POST /api/made-up", "GET /api/marketplace/does/not/exist", "DELETE /api/me/sessions/x/y"}
	made = append(made, "POST /api/v1/recipes/rcp_1:madeup", "POST /api/v1/recipe-candidates/c1:publish")
	real := []string{"GET /api/me/sessions", "GET /api/v1/recipes/rcp_1/stats", "POST /api/v1/recipes/rcp_1:rebase", "POST /api/v1/recipes/rcp_1:promote", "POST /api/v1/recipe-candidates/c1:accept"}
	if got := unservedHits(routes, loadOpenAPI(t), append(append([]string{}, made...), real...)); strings.Join(got, ",") != "DELETE /api/me/sessions/x/y,GET /api/marketplace/does/not/exist,GET /api/v1/made-up-route,POST /api/made-up,POST /api/v1/recipe-candidates/c1:publish,POST /api/v1/recipes/rcp_1:madeup" {
		t.Errorf("unserved = %v", got)
	}
}

func TestSyncOnlyCallsRoutesTheGatewayServes(t *testing.T) {
	e := syncPackSetup(t, fixed(assignmentsDoc))
	if out, err := runCommand(t, SyncCmd(), "--to", "claude", "--kind", "rules", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	requireServedByGateway(t, e.gw)
}

func TestUsageReadsTheBillingRouteTheGatewayServes(t *testing.T) {
	ps := packGateway(t, map[string]func(*packServer, http.ResponseWriter, *http.Request){
		"GET /api/v1/billing/usage": jsonReply(200, contractFixture(t, "billing-usage.json")),
	})
	if out, err := runCommand(t, UsageCmd()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	requireServedByGateway(t, ps)
}

func TestCallRefusesAServiceNameThatIsNotOneRouteSegment(t *testing.T) {
	ps := packGateway(t, map[string]func(*packServer, http.ResponseWriter, *http.Request){})
	for _, service := range []string{"../admin", "a/b", "..", "svc?x=1", "svc%2f"} {
		if _, err := runCommand(t, CallCmd(), service, "tool"); err == nil {
			t.Errorf("%q was accepted", service)
		}
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if len(ps.hits) != 0 {
		t.Errorf("requests reached the gateway: %v", ps.hits)
	}
}

// dynamicPart stands in a path for a part the code computes.
const dynamicPart = "\x00"

// matches reports whether a path the CLI builds can be this route. A computed
// part matches any text within its segment. With prefix set the path may stop
// before the route's last segment, as a base shared by several calls does.
func (r gatewayRoute) matches(path string, prefix bool) bool {
	want := strings.Split(strings.Trim(r.path, "/"), "/")
	have := strings.Split(strings.Trim(path, "/"), "/")
	if len(have) > len(want) && (len(want) == 0 || want[len(want)-1] != "{*}") {
		return false
	}
	if len(have) < len(want) && !prefix {
		return false
	}
	for i, h := range have {
		if want[min(i, len(want)-1)] == "{*}" {
			return true
		}
		w := want[i]
		if w == "{}" {
			continue
		}
		if !regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(h), regexp.QuoteMeta(dynamicPart), ".*") + "$").MatchString(w) {
			return false
		}
	}
	return true
}
