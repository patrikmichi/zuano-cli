package cli

import (
	"bytes"
	"errors"
	"time"

	"github.com/spf13/cobra"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/patrikmichi/zuano-cli/internal/client"
)

const stepUpBody = `{"error":"step_up_required","message":"Confirm this change with your passkey.","step_up":{"action":"policy_change","digest":"d1"}}`

// stepUpGateway refuses /act with a step-up challenge until the person has
// confirmed (the test flips confirmed), as the real gateway does when it finds
// a confirmation made for the same change.
type stepUpGateway struct {
	status    int
	confirmed atomic.Bool
	actCalls  atomic.Int32
	retryBody atomic.Value
}

func newStepUpGateway(t *testing.T, g *stepUpGateway) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/act" {
			t.Errorf("unexpected request %s", r.URL.Path)
			return
		}
		g.actCalls.Add(1)
		if g.confirmed.Load() {
			b, _ := io.ReadAll(r.Body)
			g.retryBody.Store(string(b))
			_, _ = io.WriteString(w, "acted")
			return
		}
		w.WriteHeader(g.status)
		_, _ = io.WriteString(w, stepUpBody)
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	return srv
}

// personConfirms is the person's answer: pressing Enter after confirming in
// the console, which is when done runs.
func personConfirms(done func()) io.Reader {
	return readerFunc(func(p []byte) (int, error) {
		if done != nil {
			done()
		}
		return copy(p, "\n"), nil
	})
}

type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// stepUpEnv replaces the prompt streams; in is what the person types.
func stepUpEnv(t *testing.T, interactive bool, in io.Reader) (*bytes.Buffer, *[]string) {
	t.Helper()
	var out bytes.Buffer
	oldOut, oldIn, oldInteractive := stepUpOut, stepUpIn, stepUpInteractive
	stepUpOut, stepUpIn, stepUpInteractive = &out, in, func() bool { return interactive }
	t.Cleanup(func() { stepUpOut, stepUpIn, stepUpInteractive = oldOut, oldIn, oldInteractive })
	return &out, stubBrowserWith(t, nil)
}

func resolveForStepUp(t *testing.T, srv *httptest.Server) *client.Client {
	t.Helper()
	c, err := client.Resolve(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The gateway answers 401; a 403 from an older one is still read as a step-up.
func TestStepUp_NamesTheActionPointsToTheConsoleAndRetriesTheSameRequestOnce(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		g := &stepUpGateway{status: status}
		srv := newStepUpGateway(t, g)
		out, opened := stepUpEnv(t, true, personConfirms(func() { g.confirmed.Store(true) }))

		resp, err := resolveForStepUp(t, srv).Post("/act", "application/json", strings.NewReader(`{"n":1}`))
		if err != nil {
			t.Fatalf("%d: %v", status, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "acted" || g.retryBody.Load() != `{"n":1}` {
			t.Errorf("%d: body %q retry body %v", status, body, g.retryBody.Load())
		}
		if g.actCalls.Load() != 2 {
			t.Errorf("%d: the request was sent %d times, want the refusal and one retry", status, g.actCalls.Load())
		}
		if len(*opened) != 1 || (*opened)[0] != srv.URL+"/" {
			t.Errorf("%d: opened %v", status, *opened)
		}
		if !strings.Contains(out.String(), `"policy_change"`) || !strings.Contains(out.String(), "passkey") {
			t.Errorf("%d: output %q lacks the action", status, out)
		}
	}
}

func TestStepUp_AskedAgainAfterTheRetryIsExit14(t *testing.T) {
	g := &stepUpGateway{status: http.StatusUnauthorized}
	srv := newStepUpGateway(t, g)
	stepUpEnv(t, true, personConfirms(nil))

	_, err := resolveForStepUp(t, srv).Get("/act")
	if got := ExitCode(err); got != 14 || g.actCalls.Load() != 2 {
		t.Errorf("exit %d (%v) after %d calls: want 14 after exactly one retry", got, err, g.actCalls.Load())
	}
}

func TestStepUp_PrintsTheLinkWhenTheBrowserFails(t *testing.T) {
	g := &stepUpGateway{status: http.StatusUnauthorized}
	srv := newStepUpGateway(t, g)
	out, _ := stepUpEnv(t, true, personConfirms(func() { g.confirmed.Store(true) }))
	stubBrowserWith(t, io.ErrClosedPipe)

	resp, err := resolveForStepUp(t, srv).Get("/act")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !strings.Contains(out.String(), srv.URL+"/") {
		t.Errorf("output lacks the console link:\n%s", out)
	}
}

func TestStepUp_WithoutAPersonStopsWithExit14AndNamesTheAction(t *testing.T) {
	g := &stepUpGateway{status: http.StatusUnauthorized}
	srv := newStepUpGateway(t, g)
	out, opened := stepUpEnv(t, false, personConfirms(nil))

	_, err := resolveForStepUp(t, srv).Get("/act")
	if got := ExitCode(err); got != 14 {
		t.Fatalf("exit = %d (%v), want 14", got, err)
	}
	if !strings.Contains(err.Error(), "policy_change") || !strings.Contains(err.Error(), "console") {
		t.Errorf("error %q lacks the action or the console", err)
	}
	if len(*opened) != 0 || g.actCalls.Load() != 1 || out.Len() != 0 {
		t.Errorf("opened %v, act calls %d, output %q: nothing may be opened, asked or retried", *opened, g.actCalls.Load(), out)
	}
}

func TestStepUp_NoAnswerEndsWithExit14(t *testing.T) {
	g := &stepUpGateway{status: http.StatusUnauthorized}
	srv := newStepUpGateway(t, g)
	stepUpEnv(t, true, strings.NewReader(""))

	_, err := resolveForStepUp(t, srv).Get("/act")
	if got := ExitCode(err); got != 14 || g.actCalls.Load() != 1 {
		t.Errorf("exit %d (%v) after %d calls", got, err, g.actCalls.Load())
	}
}

func TestStepUp_ZuanoCallExitsWith14WhenNobodyIsAtTheKeyboard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, stepUpBody)
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	stepUpEnv(t, false, strings.NewReader(""))

	_, err := runCommand(t, CallCmd(), "stripe", "create_refund")
	if got := ExitCode(err); got != 14 {
		t.Fatalf("exit = %d (%v), want 14", got, err)
	}
	if err == nil || !strings.Contains(err.Error(), "policy_change") {
		t.Errorf("err = %v, want the action", err)
	}
}

func TestStepUpPage_SendsSiteActionsToTheirDashboardPages(t *testing.T) {
	for action, want := range map[string]string{"artifact_public": "/pages/sites", "artifact_label_set": "/settings/artifacts", "policy_change": "/"} {
		if got := stepUpPage(action); got != want {
			t.Errorf("stepUpPage(%q) = %q, want %q", action, got, want)
		}
	}
}

// Every change made through gatewayWrite meets a step-up the same way: the
// person is sent to the console, and the same request goes out again, whatever
// the method, with or without a body and with --json.
func TestStepUp_GatewayWriteConfirmsAndRetriesEveryKindOfChange(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodDelete, "/act", nil},
		{http.MethodPut, "/act", map[string]any{"agents_may_export": true}},
		{http.MethodPost, "/act", map[string]any{"kind": "endpoint"}},
		{http.MethodPatch, "/act", map[string]any{"a": 1}},
	} {
		for _, jsonOut := range []bool{false, true} {
			g := &stepUpGateway{status: http.StatusUnauthorized}
			srv := newStepUpGateway(t, g)
			var prompt *bytes.Buffer
			prompt, _ = stepUpEnv(t, true, personConfirms(func() { g.confirmed.Store(true) }))
			c := resolveForStepUp(t, srv)
			var stdout bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&stdout)
			cmd.SetContext(t.Context())
			raw, err := gatewayWrite(cmd, c, jsonOut, tc.method, tc.path, tc.body, nil)
			if err != nil || string(raw) != "acted" || g.actCalls.Load() != 2 {
				t.Errorf("%s json=%v: %q %v after %d calls", tc.method, jsonOut, raw, err, g.actCalls.Load())
			}
			if !strings.Contains(prompt.String(), "passkey") || strings.Contains(stdout.String(), "passkey") {
				t.Errorf("%s json=%v: the prompt belongs on standard error: prompt %q stdout %q", tc.method, jsonOut, prompt, &stdout)
			}
		}
	}
}

// With nobody to ask there is no prompt and nothing waits: exit 14, and the
// request is not repeated.
func TestStepUp_GatewayWriteWithoutATerminalStopsWithExit14(t *testing.T) {
	for _, method := range []string{http.MethodDelete, http.MethodPut, http.MethodPost} {
		g := &stepUpGateway{status: http.StatusUnauthorized}
		srv := newStepUpGateway(t, g)
		stepUpEnv(t, false, readerFunc(func([]byte) (int, error) { select {} }))
		done := make(chan error, 1)
		go func() {
			cmd := &cobra.Command{}
			cmd.SetContext(t.Context())
			_, err := gatewayWrite(cmd, resolveForStepUp(t, srv), true, method, "/act", map[string]any{"a": 1}, nil)
			done <- err
		}()
		select {
		case err := <-done:
			var su *client.StepUpRequiredError
			if ExitCode(err) != 14 || !errors.As(err, &su) || su.Action != "policy_change" {
				t.Errorf("%s: exit %d, %v", method, ExitCode(err), err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: waited for a person who is not there", method)
		}
		if g.actCalls.Load() != 1 {
			t.Errorf("%s: sent %d times", method, g.actCalls.Load())
		}
	}
}

func TestStepUp_ComplianceExportsDeleteIsConfirmedAndRetried(t *testing.T) {
	var calls atomic.Int32
	var confirmed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodDelete || r.URL.Path != "/api/compliance/exports/exp_1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if !confirmed.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"step_up_required","step_up":{"action":"compliance_export_delete","digest":"d"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"deleted":true}`)
	}))
	t.Cleanup(srv.Close)
	withAPIKeyGateway(t, srv)
	out, _ := stepUpEnv(t, true, personConfirms(func() { confirmed.Store(true) }))
	got, err := runCommand(t, ComplianceCmd(), "exports", "delete", "exp_1", "--yes")
	if err != nil || !strings.Contains(got, "Deleted exp_1") || calls.Load() != 2 {
		t.Errorf("%v after %d calls:\n%s", err, calls.Load(), got)
	}
	if !strings.Contains(out.String(), "compliance_export_delete") {
		t.Errorf("the prompt did not name the action: %q", out)
	}
	// Without a terminal: exit 14 and nothing deleted.
	calls.Store(0)
	confirmed.Store(false)
	stepUpEnv(t, false, nil)
	_, err = runCommand(t, ComplianceCmd(), "exports", "delete", "exp_1", "--yes", "--json")
	if ExitCode(err) != 14 || calls.Load() != 1 {
		t.Errorf("exit %d (%v) after %d calls", ExitCode(err), err, calls.Load())
	}
}
