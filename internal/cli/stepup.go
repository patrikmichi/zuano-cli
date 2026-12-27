package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/config"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// The prompt streams and the terminal check are variables so tests can
// replace them.
var (
	stepUpOut = io.Writer(os.Stderr)
	stepUpIn  = io.Reader(os.Stdin)
	// stepUpInteractive is true when a person can be asked to confirm in the
	// console: not an agent session and a terminal on stdin.
	stepUpInteractive = func() bool { return !config.AgentMode() && canPrompt(os.Stdin) }
)

func init() { client.SetDefaultStepUpHandler(completeStepUp) }

// stepUpPages are the console pages where an action is confirmed, for the
// actions that have one; any other action is confirmed from the console's
// front page.
var stepUpPages = map[string]string{
	"firewall_pin_approve": "/firewall",
	"firewall_release":     "/firewall",
	"artifact_public":      "/pages/sites",
	"artifact_label_set":   "/settings/artifacts",
}

func stepUpPage(action string) string {
	if page, ok := stepUpPages[action]; ok {
		return page
	}
	return "/"
}

// stepUpLink is the page to confirm on. A confirmation page the gateway named
// must be on the gateway's own origin; anything else is refused rather than
// opened, since the person is about to sign in there with a passkey.
func stepUpLink(gateway, page string) (string, error) {
	if strings.HasPrefix(page, "/") {
		return gatewayLink(gateway, page)
	}
	base, err := url.Parse(gateway)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(page)
	if err != nil || u.Scheme != base.Scheme || u.Host != base.Host || u.User != nil {
		return "", fmt.Errorf("the gateway named a confirmation page outside %s (%q); it was not opened", gateway, textsafe.Clean(page))
	}
	return u.String(), nil
}

// completeStepUp asks the person to confirm the action with a passkey in the
// console. The passkey works only in a signed-in browser, so the CLI cannot do
// it: it names the action, points to the console and, once the person says it
// is done, lets the same request go out again. Without a person at the keyboard
// it stops with exit status 14.
func completeStepUp(_ context.Context, ch client.StepUpChallenge, _ *client.Client) error {
	if !stepUpInteractive() {
		// Nobody to ask: the link is neither printed nor opened.
		return &client.StepUpRequiredError{Action: ch.Action, Digest: ch.Digest}
	}
	page := stepUpPage(ch.Action)
	if ch.ConfirmURL != "" {
		page = ch.ConfirmURL
	}
	link, err := stepUpLink(ch.Gateway, page)
	if err != nil {
		return err
	}
	what := "This action"
	if ch.Action != "" {
		what = fmt.Sprintf("The action %q", textsafe.Clean(ch.Action))
	}
	fmt.Fprintf(stepUpOut, "%s needs your confirmation with a passkey, which only a signed-in browser can give.\n", what)
	presentLink(stepUpOut, link, true, "Confirm it in the console")
	fmt.Fprint(stepUpOut, "Press Enter once you have confirmed it to try again, or Ctrl-C to cancel: ")
	if _, err := bufio.NewReader(stepUpIn).ReadString('\n'); err != nil {
		return &client.StepUpRequiredError{Action: ch.Action, Digest: ch.Digest}
	}
	return nil
}
