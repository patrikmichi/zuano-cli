package cli

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestSessions_ListMarksTheCurrentSessionAndPrintsJSONUnchanged(t *testing.T) {
	body := contractFixture(t, "sessions.json")
	approvalsGateway(t, map[string]func(http.ResponseWriter, map[string]any){
		"GET /api/me/sessions": reply(200, body),
	})
	out, err := runCommand(t, SessionsCmd(), "list")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ses_browser1 (this one)", "admin", "ses_viewer1", "viewer", "2026-10-23T08:00:00.000Z", "Firefox on Linux 203.0.113.0/24"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	out, err = runCommand(t, SessionsCmd(), "list", "--json")
	if err != nil || strings.TrimSpace(out) != strings.TrimSpace(body) {
		t.Fatalf("--json = %q, %v", out, err)
	}
}

// The gateway ends one session with DELETE ?id= and every session, refresh
// family and CLI key with a bare DELETE (?include=current also ends this one).
func TestSessions_EndAndEndAllUseDELETEWithTheGatewaysQuery(t *testing.T) {
	_, bodies := approvalsGateway(t, map[string]func(http.ResponseWriter, map[string]any){
		"DELETE /api/me/sessions?id=ses_browser1": reply(200, `{"ended":1}`),
		"DELETE /api/me/sessions?include=current": reply(200, `{"sessions":2,"families":1,"keys":3}`),
	})
	out, err := runCommand(t, SessionsCmd(), "end", "ses_browser1")
	if err != nil || !strings.Contains(out, "Ended ses_browser1") {
		t.Fatalf("end: %q, %v", out, err)
	}
	out, err = runCommand(t, SessionsCmd(), "end-all")
	if err != nil || !strings.Contains(out, "2 sessions, 1 refresh families and 3 CLI keys ended") {
		t.Fatalf("end-all: %q, %v", out, err)
	}
	if len(*bodies) != 0 {
		t.Errorf("posts = %d, want none", len(*bodies))
	}
	if _, err := runCommand(t, SessionsCmd(), "revoke-all"); err != nil {
		t.Errorf("the old name no longer works: %v", err)
	}
}

func TestSessions_AnExpiredTokenIsReportedAsRevoked(t *testing.T) {
	approvalsGateway(t, map[string]func(http.ResponseWriter, map[string]any){
		"GET /api/me/sessions": reply(401, `{"error":"Unauthorized"}`),
	})
	_, err := runCommand(t, SessionsCmd(), "list")
	if !errors.Is(err, errTokenRevoked) {
		t.Fatalf("err = %v", err)
	}
}
