package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// fixtureProblems checks a fixture against one alternative of a response schema.
func fixtureProblems(t *testing.T, method, path, fixture string, alternative int) []string {
	t.Helper()
	op, _, ok := loadOpenAPI(t).operationFor(method, path)
	if !ok {
		t.Fatalf("%s %s is not in the gateway's OpenAPI document", method, path)
	}
	schema := openAPIResponseSchema(t, op, "200")
	if alts, ok := schema["oneOf"].([]any); ok {
		schema = alts[alternative].(map[string]any)
	}
	var doc any
	if err := json.Unmarshal([]byte(contractFixture(t, fixture)), &doc); err != nil {
		t.Fatal(err)
	}
	return schemaProblems(schema, doc, fixture)
}

func TestListFixturesAreWhatTheGatewaysSchemasDescribe(t *testing.T) {
	for _, c := range []struct {
		path, fixture string
		alternative   int
	}{
		{"/api/v1/triggers", "triggers-list-page1.json", 0},
		{"/api/v1/triggers", "triggers-list-page2.json", 0},
		{"/api/v1/webhooks/endpoints", "webhooks-endpoints.json", 0},
		{"/api/v1/webhooks/subscriptions", "webhooks-subscriptions.json", 0},
		{"/api/v1/webhooks/subscriptions", "webhooks-subscriptions-project.json", 1},
	} {
		if problems := fixtureProblems(t, http.MethodGet, c.path, c.fixture, c.alternative); len(problems) > 0 {
			t.Errorf("%s: %s", c.fixture, strings.Join(problems, "; "))
		}
	}
}

func TestWebhooksList_ReadsItemsOfEndpointsAndBothSubscriptionShapes(t *testing.T) {
	for _, sub := range []string{"webhooks-subscriptions.json", "webhooks-subscriptions-project.json"} {
		approvalsGateway(t, handlers{
			"GET /api/v1/webhooks/endpoints":     reply(200, contractFixture(t, "webhooks-endpoints.json")),
			"GET /api/v1/webhooks/triggers":      reply(200, contractFixture(t, "webhooks-triggers.json")),
			"GET /api/v1/webhooks/subscriptions": reply(200, contractFixture(t, sub)),
		})
		out, err := runCommand(t, WebhooksCmd(), "list")
		if err != nil {
			t.Fatalf("%s: %v", sub, err)
		}
		for _, want := range []string{"Endpoints (1)", "whe_k3j2h1g0f9  active  github", "Subscriptions (1)", "whs_p9o8i7u6y5  active  approval.*,run.finished  https://example.com/hooks"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output lacks %q:\n%s", sub, want, out)
			}
		}
	}
}

func TestTriggersList_ReadsItemsAndFollowsNextCursor(t *testing.T) {
	approvalsGateway(t, handlers{
		"GET /api/v1/triggers":           reply(200, contractFixture(t, "triggers-list-page1.json")),
		"GET /api/v1/triggers?cursor=c2": reply(200, contractFixture(t, "triggers-list-page2.json")),
	})
	out, err := runCommand(t, TriggersCmd(), "list")
	if err != nil || !strings.Contains(out, "wtr_2  github.push  on") || strings.Contains(out, "wtr_3") || !strings.Contains(out, "More: --cursor c2") {
		t.Errorf("first page: %v\n%s", err, out)
	}
	out, err = runCommand(t, TriggersCmd(), "list", "--cursor", "c2")
	if err != nil || !strings.Contains(out, "wtr_3  stripe.invoice_paid  off") || strings.Contains(out, "More:") {
		t.Errorf("last page: %v\n%s", err, out)
	}
	out, err = runCommand(t, TriggersCmd(), "list", "--all")
	if err != nil || !strings.Contains(out, "wtr_2") || !strings.Contains(out, "wtr_3") || strings.Contains(out, "More:") {
		t.Errorf("--all: %v\n%s", err, out)
	}
	out, err = runCommand(t, TriggersCmd(), "list", "--all", "--json")
	var doc struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	if err != nil || json.Unmarshal([]byte(out), &doc) != nil || len(doc.Items) != 2 || doc.Items[1].Name != "invoices" || doc.NextCursor != nil {
		t.Errorf("--all --json: %v\n%s", err, out)
	}
}

func TestTriggersList_StopsWhenTheGatewayRepeatsACursor(t *testing.T) {
	approvalsGateway(t, handlers{
		"GET /api/v1/triggers":           reply(200, `{"items":[{"id":"wtr_2","type":"a","enabled":true,"binding":{"kind":"deliver"},"registration":{"status":"active"}}],"next_cursor":"c2"}`),
		"GET /api/v1/triggers?cursor=c2": reply(200, `{"items":[],"next_cursor":"c2"}`),
	})
	if out, err := runCommand(t, TriggersCmd(), "list", "--all"); err != nil || !strings.Contains(out, "wtr_2") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestGatewayStatusError_PrefersTheMessageOverTheCode(t *testing.T) {
	for name, body := range map[string]string{
		"code and message": `{"error":"forbidden","message":"Only an administrator can do this."}`,
		"error only":       `{"error":"Only an administrator can do this."}`,
	} {
		err := gatewayStatusError(http.StatusForbidden, []byte(body))
		if err == nil || !strings.Contains(err.Error(), "Only an administrator can do this. (HTTP 403)") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A page's next_cursor is a string while more follow, and null on the last.
func TestWebhooksList_FollowsNextCursorAndReadsTriggersAsItems(t *testing.T) {
	approvalsGateway(t, handlers{
		"GET /api/v1/webhooks/endpoints":           reply(200, `{"items":[{"id":"whe_one","status":"active","name":"github"}],"next_cursor":"c2"}`),
		"GET /api/v1/webhooks/endpoints?cursor=c2": reply(200, `{"items":[{"id":"whe_two","status":"active","name":"stripe"}],"next_cursor":null}`),
		"GET /api/v1/webhooks/triggers":            reply(200, `{"items":[{"id":"wtr_a","name":"triage","enabled":true}],"next_cursor":null}`),
		"GET /api/v1/webhooks/subscriptions":       reply(200, `{"items":[],"next_cursor":null}`),
	})
	out, err := runCommand(t, WebhooksCmd(), "list")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Endpoints (2)", "whe_one", "whe_two", "Triggers (1)", "wtr_a"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestWebhooksList_JSONWritesAnEmptyCollectionAsAnArray(t *testing.T) {
	empty := reply(200, `{"items":[],"next_cursor":null}`)
	approvalsGateway(t, handlers{
		"GET /api/v1/webhooks/endpoints":     empty,
		"GET /api/v1/webhooks/triggers":      empty,
		"GET /api/v1/webhooks/subscriptions": empty,
	})
	out, err := runCommand(t, WebhooksCmd(), "list", "--json")
	if want := `{"endpoints":[],"triggers":[],"subscriptions":[]}`; err != nil || strings.TrimSpace(out) != want {
		t.Errorf("got %v\n%s\nwant %s", err, out, want)
	}
}

// A gateway that predates snake_case subscriptions sent eventTypes.
func TestWebhooksList_StillReadsCamelCaseSubscriptions(t *testing.T) {
	approvalsGateway(t, handlers{
		"GET /api/v1/webhooks/endpoints":     reply(200, `{"items":[],"next_cursor":null}`),
		"GET /api/v1/webhooks/triggers":      reply(200, `{"items":[],"next_cursor":null}`),
		"GET /api/v1/webhooks/subscriptions": reply(200, `{"items":[{"id":"whs_old","status":"active","url":"https://example.com/h","eventTypes":["run.finished"]}],"next_cursor":null}`),
	})
	if out, err := runCommand(t, WebhooksCmd(), "list"); err != nil || !strings.Contains(out, "run.finished") {
		t.Errorf("%v\n%s", err, out)
	}
}
