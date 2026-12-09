package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/config"
	"github.com/patrikmichi/zuano-cli/internal/policyfile"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// Exit statuses of the policy commands.
const (
	exitPolicyInvalid  = 40
	exitPolicyConflict = 41
	exitPolicyManaged  = 42
	exitPlanChanges    = 2
)

var policyPollDelay = 3 * time.Second

func refuseAgentPolicy(what string) error {
	if config.AgentMode() {
		return &ExitError{Code: exitDenied, Msg: fmt.Sprintf("%s changes the organisation's policy and is for a person or a CI job: it is refused while ZUANO_AGENT is set", what)}
	}
	return nil
}

type policyDirFlag struct{ dir string }

func (f *policyDirFlag) bind(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.dir, "dir", brand.Name, "Directory of policy files")
}

// invalidPolicy reports problems and ends with status 40.
func invalidPolicy(w io.Writer, diags []policyfile.Diag) error {
	for _, d := range diags {
		fmt.Fprintf(w, "  %s\n", textsafe.Clean(d.String()))
	}
	return &ExitError{Code: exitPolicyInvalid, Msg: fmt.Sprintf("the policy is not valid (%d problem(s))", len(diags))}
}

// loadPolicy reads and checks the directory without a gateway.
func loadPolicy(cmd *cobra.Command, dir string) (*policyfile.Doc, error) {
	doc, err := policyfile.Load(dir)
	if err != nil {
		return nil, &ExitError{Code: exitPolicyInvalid, Msg: err.Error()}
	}
	diags, err := doc.Validate()
	if err != nil {
		return nil, err
	}
	if len(diags) > 0 {
		return nil, invalidPolicy(cmd.ErrOrStderr(), diags)
	}
	return doc, nil
}

// policyFailure maps a failed policy request to its exit status.
func policyFailure(w io.Writer, r gatewayReply) error {
	var body struct {
		Error       string            `json:"error"`
		Message     string            `json:"message"`
		Diagnostics []policyfile.Diag `json:"diagnostics"`
		Problems    []string          `json:"problems"`
		// Errors is the list's earlier name, still read for a gateway that sends it.
		Errors []policyfile.Diag `json:"errors"`
	}
	_ = json.Unmarshal(r.Body, &body)
	switch body.Error {
	case "policy_invalid":
		diags := body.Diagnostics
		if len(diags) == 0 {
			diags = body.Errors
		}
		if len(diags) == 0 {
			// A section or pack the gateway refuses lists sentences, or only the message.
			for _, p := range body.Problems {
				diags = append(diags, policyfile.Diag{Message: p})
			}
		}
		if len(diags) == 0 && body.Message != "" {
			diags = []policyfile.Diag{{Message: body.Message}}
		}
		return invalidPolicy(w, diags)
	case "policy_conflict":
		return &ExitError{Code: exitPolicyConflict, Msg: fmt.Sprintf("the live policy changed since the plan was made: run `%s` again", brand.Cmd("policy plan"))}
	case "browser_session_required":
		return errBrowserSessionOnly
	case "policy_pending_expired":
		return &ExitError{Code: exitExpired, Msg: "the approval expired; apply again"}
	case "policy_pending_decided":
		return &ExitError{Code: exitPolicyConflict, Msg: "an administrator already decided this change"}
	case "policy_managed_in_git":
		return &ExitError{Code: exitPolicyManaged, Msg: "the policy is managed in Git: change it by pull request, or use break-glass in the dashboard"}
	}
	return r.failure()
}

// PolicyCmd returns `zuano policy`.
func PolicyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "policy",
		Short: "Manage the organisation's policy as files",
		Long: `The organisation's risk policy, grants, groups, approval settings, agent rules
and security settings can be kept as YAML files in a Git repository: reviewed
as a pull request, checked with 'plan' and applied with 'apply'. Every change,
from the dashboard or from a file, becomes a numbered release that can be
rolled back.

In a GitHub Actions or GitLab job the commands sign in with the job's OIDC
token, so no secret is stored; 'init --ci github' or '--ci gitlab' writes the
pipeline.

exit status
  0   done (plan: also when there are changes, unless --detailed-exitcode)
  2   plan --detailed-exitcode: there are changes
  10  refused for an agent session
  12  apply is waiting for an approval; resume with --resume
  14  a passkey confirmation is needed and nobody can give it
  40  the files are not a valid policy
  41  the live policy changed since the plan: plan again
  42  the policy is managed in Git; change it by pull request`,
	}
	cmd.AddCommand(policyExplainCmd(), policyInitCmd(), policyFmtCmd(), policyValidateCmd(), policyExportCmd(), policyPlanCmd(), policyApplyCmd(),
		policyStatusCmd(), policyDiffCmd(), policyReleasesCmd(), policyRollbackCmd(), policyFreezeCmd())
	return cmd
}

func policyInitCmd() *cobra.Command {
	var d policyDirFlag
	var f approvalFlags
	var ci string
	var fromLive bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create a policy directory, optionally from the live policy, with a CI pipeline",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			path := filepath.Join(d.dir, "policy.yaml")
			if _, err := os.Stat(path); err == nil && !fromLive {
				return fmt.Errorf("%s already exists; nothing was written", textsafe.Clean(path))
			}
			header := ""
			if gw, err := config.GatewayURL(); err == nil && gw != "" && !Offline() {
				header = "# yaml-language-server: $schema=" + strings.TrimRight(gw, "/") + "/schemas/policy/v1.json\n"
			}
			content := header + "version: 1\norg: my-org   # your organisation's slug\n"
			var live []policyfile.File
			if fromLive {
				c, err := policyClient(cmd.Context(), f.gatewayURL)
				if err != nil {
					return err
				}
				if live, err = fetchPolicyFiles(cmd, c); err != nil {
					return err
				}
				if err := checkPolicyFilesFree(d.dir, live); err != nil {
					return err
				}
			}
			if err := os.MkdirAll(d.dir, 0o755); err != nil {
				return err
			}
			if fromLive {
				for _, file := range live {
					target := filepath.Join(d.dir, filepath.FromSlash(file.Path))
					if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(target, []byte(file.Content), 0o644); err != nil {
						return err
					}
					fmt.Fprintf(out, "Wrote %s.\n", textsafe.Clean(target))
				}
			} else {
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					return err
				}
				fmt.Fprintf(out, "Wrote %s.\n", textsafe.Clean(path))
			}
			if ci != "" {
				name, body, err := policyfile.CI(ci, d.dir)
				if err != nil {
					return err
				}
				if _, err := os.Stat(name); err == nil {
					return fmt.Errorf("%s already exists; left as it is", name)
				}
				if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
					return err
				}
				fmt.Fprintf(out, "Wrote %s. Set the variable %s_URL to the gateway's address.\n", name, envPrefix)
			}
			fmt.Fprintf(out, "Check it with `%s`.\n", brand.Cmd("policy validate"))
			return nil
		},
	}
	d.bind(cmd)
	f.bind(cmd, "Unused")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().StringVar(&ci, "ci", "", "Also write a pipeline that plans on review and applies on merge: github or gitlab")
	cmd.Flags().BoolVar(&fromLive, "from-live", false, "Start from the organisation's current policy")
	return cmd
}

func policyFmtCmd() *cobra.Command {
	var d policyDirFlag
	var check bool
	cmd := &cobra.Command{
		Use:   "fmt",
		Short: "Rewrite the policy files in the canonical layout",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			doc, err := policyfile.Load(d.dir)
			if err != nil {
				return &ExitError{Code: exitPolicyInvalid, Msg: err.Error()}
			}
			var changed []string
			for _, f := range doc.Files {
				formatted, err := policyfile.Format([]byte(f.Content))
				if err != nil {
					return &ExitError{Code: exitPolicyInvalid, Msg: fmt.Sprintf("%s: %v", f.Path, err)}
				}
				if string(formatted) == f.Content {
					continue
				}
				changed = append(changed, f.Path)
				if !check {
					if err := os.WriteFile(filepath.Join(d.dir, filepath.FromSlash(f.Path)), formatted, 0o644); err != nil {
						return err
					}
				}
			}
			out := cmd.OutOrStdout()
			for _, p := range changed {
				fmt.Fprintln(out, textsafe.Clean(p))
			}
			if check && len(changed) > 0 {
				return &ExitError{Code: 1, Msg: fmt.Sprintf("%d file(s) need formatting: run `%s`", len(changed), brand.Cmd("policy fmt"))}
			}
			return nil
		},
	}
	d.bind(cmd)
	cmd.Flags().BoolVar(&check, "check", false, "Only list files that need formatting; change nothing")
	return cmd
}

func policyValidateCmd() *cobra.Command {
	var d policyDirFlag
	var f approvalFlags
	var offline bool
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Check the files against the schema, and with a gateway against the catalog",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			doc, err := loadPolicy(cmd, d.dir)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if offline || Offline() {
				fmt.Fprintln(out, "The files match the schema. Run without --offline to check them against the gateway's catalog.")
				return nil
			}
			if gw, err := config.GatewayURL(); err != nil || gw == "" {
				fmt.Fprintln(out, "The files match the schema. No gateway is configured, so references were not checked.")
				return nil
			}
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			r, err := gatewayExchange(cmd.Context(), c, http.MethodPost, "/api/v1/policy/validate", map[string]any{"files": doc.Files}, nil)
			if err != nil {
				return err
			}
			if !r.ok() {
				return policyFailure(cmd.ErrOrStderr(), r)
			}
			fmt.Fprintln(out, "The policy is valid.")
			return nil
		},
	}
	d.bind(cmd)
	f.bind(cmd, "Unused")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().BoolVar(&offline, "offline", false, "Check the schema only; never contact the gateway")
	return cmd
}

// fetchPolicyFiles reads the live policy as the files it was applied from.
func fetchPolicyFiles(cmd *cobra.Command, c *client.Client) ([]policyfile.File, error) {
	var doc struct {
		Files []policyfile.File `json:"files"`
	}
	if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/v1/policy/document", nil, &doc); err != nil {
		return nil, policyRouteError(err)
	}
	for _, f := range doc.Files {
		if !filepath.IsLocal(filepath.FromSlash(f.Path)) {
			return nil, fmt.Errorf("the gateway named a policy file outside the directory: %s", textsafe.Clean(f.Path))
		}
	}
	return doc.Files, nil
}

// checkPolicyFilesFree refuses to overwrite a file the directory already has.
func checkPolicyFilesFree(dir string, files []policyfile.File) error {
	for _, f := range files {
		target := filepath.Join(dir, filepath.FromSlash(f.Path))
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("%s already exists; nothing was written", textsafe.Clean(target))
		}
	}
	return nil
}

func policyExportCmd() *cobra.Command {
	var f approvalFlags
	var format string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Print the live policy as the files it consists of",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "yaml" && format != "json" {
				return fmt.Errorf("invalid --format %q: use yaml or json", textsafe.Clean(format))
			}
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Files []policyfile.File `json:"files"`
			}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/v1/policy/document", nil, &doc)
			if err != nil {
				return policyRouteError(err)
			}
			out := cmd.OutOrStdout()
			if format == "json" {
				printRaw(out, raw)
				return nil
			}
			for _, file := range doc.Files {
				fmt.Fprintf(out, "# file: %s\n%s", textsafe.Clean(file.Path), file.Content)
				if !strings.HasSuffix(file.Content, "\n") {
					fmt.Fprintln(out)
				}
			}
			return nil
		},
	}
	f.bind(cmd, "Unused")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().StringVar(&format, "format", "yaml", "yaml (each file under a header) or json")
	return cmd
}

// errBrowserSessionOnly is the refusal of the policy routes the gateway serves
// only to a signed-in dashboard session.
var errBrowserSessionOnly = &ExitError{Code: 1, Msg: "the gateway accepts this only from a signed-in browser session: use the dashboard under Admin, Policies"}

// policyRouteError names a browser-session refusal the way every policy
// command does; any other error passes through.
func policyRouteError(err error) error {
	var refusal *gatewayRefusal
	if errors.As(err, &refusal) && refusal.Code == "browser_session_required" {
		return errBrowserSessionOnly
	}
	return err
}

// gatewayPlan is a plan as POST /api/v1/policy/plan answers it.
type gatewayPlan struct {
	ID   string `json:"id"`
	Plan struct {
		BaseReleaseID  *string `json:"baseReleaseId"`
		Classification string  `json:"classification"`
		Changes        []struct {
			Path   string          `json:"path"`
			Kind   string          `json:"kind"`
			File   string          `json:"file"`
			Line   int             `json:"line"`
			Before json.RawMessage `json:"before"`
			After  json.RawMessage `json:"after"`
		} `json:"changes"`
		Loosening []struct {
			Path string `json:"path"`
		} `json:"loosening"`
		Decisions []struct {
			Service    string `json:"service"`
			Risk       string `json:"risk"`
			Before     string `json:"before"`
			After      string `json:"after"`
			Direction  string `json:"direction"`
			Identities int    `json:"identities"`
		} `json:"decisions"`
	} `json:"plan"`
}

func (g gatewayPlan) toPlan() policyfile.Plan {
	p := policyfile.Plan{ID: g.ID, Classification: g.Plan.Classification}
	if g.Plan.BaseReleaseID != nil {
		p.ParentID = *g.Plan.BaseReleaseID
	}
	absent := func(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }
	for _, c := range g.Plan.Changes {
		op := "changed"
		switch {
		case absent(c.Before) && !absent(c.After):
			op = "added"
		case !absent(c.Before) && absent(c.After):
			op = "removed"
		}
		p.Changes = append(p.Changes, policyfile.Change{Op: op, Kind: c.Kind, Path: c.Path, File: c.File, Line: c.Line})
	}
	for _, l := range g.Plan.Loosening {
		p.Loosening = append(p.Loosening, l.Path)
	}
	for _, d := range g.Plan.Decisions {
		p.Impact = append(p.Impact, policyfile.Impact{Service: d.Service, Risk: d.Risk, From: d.Before, To: d.After, Identities: d.Identities, Loosening: d.Direction == "loosening"})
	}
	return p
}

// requestPlan sends the files for a plan against the live policy and decodes
// the answer.
func requestPlan(cmd *cobra.Command, c *client.Client, doc *policyfile.Doc) (policyfile.Plan, []byte, error) {
	r, err := gatewayExchange(cmd.Context(), c, http.MethodPost, "/api/v1/policy/plan", map[string]any{"files": doc.Files}, nil)
	if err != nil {
		return policyfile.Plan{}, nil, err
	}
	if !r.ok() {
		return policyfile.Plan{}, nil, policyFailure(cmd.ErrOrStderr(), r)
	}
	var res gatewayPlan
	if err := json.Unmarshal(r.Body, &res); err != nil || res.ID == "" {
		return policyfile.Plan{}, nil, errors.New("the gateway's plan could not be read")
	}
	return res.toPlan(), r.Body, nil
}

func policyPlanCmd() *cobra.Command {
	var d policyDirFlag
	var f approvalFlags
	var format, outFile string
	var failLoosening, detailed bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Show what applying the files would change and who it affects, changing nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "table" && format != "markdown" && format != "json" {
				return fmt.Errorf("invalid --format %q: use table, markdown or json", textsafe.Clean(format))
			}
			doc, err := loadPolicy(cmd, d.dir)
			if err != nil {
				return err
			}
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if errors.Is(err, errNoCICredentials) {
				fmt.Fprintln(cmd.OutOrStdout(), "Plan skipped: "+err.Error()+".")
				return nil
			}
			if err != nil {
				return err
			}
			plan, raw, err := requestPlan(cmd, c, doc)
			if err != nil {
				return err
			}
			var rendered string
			switch format {
			case "json":
				rendered = string(raw)
			case "markdown":
				rendered = plan.RenderMarkdown()
			default:
				var sb strings.Builder
				plan.RenderTable(&sb)
				rendered = sb.String()
			}
			if outFile != "" {
				if err := os.WriteFile(outFile, []byte(rendered), 0o644); err != nil {
					return err
				}
			} else {
				fmt.Fprint(cmd.OutOrStdout(), rendered)
				if !strings.HasSuffix(rendered, "\n") {
					fmt.Fprintln(cmd.OutOrStdout())
				}
			}
			if failLoosening && plan.IsLoosening() {
				return &ExitError{Code: 1, Msg: "the plan loosens the policy and --fail-on-loosening is set"}
			}
			if detailed && plan.HasChanges() {
				return &ExitError{Code: exitPlanChanges}
			}
			return nil
		},
	}
	d.bind(cmd)
	f.bind(cmd, "Unused: use --format json")
	_ = cmd.Flags().MarkHidden("json")
	fl := cmd.Flags()
	fl.StringVar(&format, "format", "table", "table, markdown or json")
	fl.StringVar(&outFile, "out", "", "Write the plan to this file instead of standard output")
	fl.BoolVar(&failLoosening, "fail-on-loosening", false, "Exit 1 when the plan loosens the policy")
	fl.BoolVar(&detailed, "detailed-exitcode", false, "Exit 2 when there are changes")
	return cmd
}

func policyApplyCmd() *cobra.Command {
	var d policyDirFlag
	var f approvalFlags
	var wait int
	var resume string
	var autoApprove bool
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Apply the files as a new policy release",
		Long: `Shows the plan, asks (unless --auto-approve, which only skips this local
question) and applies. When the organisation requires an approval for this
change, apply is held: an administrator reviews the impact and confirms with a
passkey. --wait follows it for that many seconds; otherwise, or when it runs
out, apply exits 12 and 'apply --resume <id>' completes it later.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := refuseAgentPolicy(brand.Cmd("policy apply")); err != nil {
				return err
			}
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if resume != "" {
				return waitPending(cmd, c, resume, time.Duration(wait)*time.Second)
			}
			doc, err := loadPolicy(cmd, d.dir)
			if err != nil {
				return err
			}
			plan, _, err := requestPlan(cmd, c, doc)
			if err != nil {
				return err
			}
			plan.RenderTable(out)
			if !plan.HasChanges() {
				return nil
			}
			if !autoApprove {
				if err := confirmOrYes(cmd, false, "\nApply this policy?"); err != nil {
					return err
				}
			}
			var parent any
			if plan.ParentID != "" {
				parent = plan.ParentID
			}
			r, err := gatewayExchange(cmd.Context(), c, http.MethodPost, "/api/v1/policy/releases", map[string]any{"files": doc.Files, "expectedParentId": parent}, nil)
			if err != nil {
				return err
			}
			switch {
			case r.Status == http.StatusAccepted:
				var held struct {
					ID  string `json:"pendingApplyId"`
					URL string `json:"url"`
				}
				if err := json.Unmarshal(r.Body, &held); err != nil || held.ID == "" {
					return errors.New("the gateway held the apply but did not say which")
				}
				fmt.Fprintf(out, "Held for approval (%s).\n", textsafe.Clean(held.ID))
				if link, err := gatewayLink(c.GatewayURL, held.URL); err == nil {
					fmt.Fprintf(out, "An administrator decides it at %s\n", textsafe.Clean(link))
				}
				return waitPending(cmd, c, held.ID, time.Duration(wait)*time.Second)
			case !r.ok():
				return policyFailure(cmd.ErrOrStderr(), r)
			}
			var res struct {
				Changed bool `json:"changed"`
				Release struct {
					ID string `json:"id"`
				} `json:"release"`
			}
			_ = json.Unmarshal(r.Body, &res)
			if !res.Changed {
				fmt.Fprintln(out, "No changes. The live policy matches these files.")
				return nil
			}
			fmt.Fprintf(out, "Applied as release %s.\n", textsafe.Clean(res.Release.ID))
			return nil
		},
	}
	d.bind(cmd)
	f.bind(cmd, "Unused")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().IntVar(&wait, "wait", 0, "Seconds to wait for an approval")
	cmd.Flags().StringVar(&resume, "resume", "", "Wait for a held apply (pending_...) to be decided")
	cmd.Flags().BoolVar(&autoApprove, "auto-approve", false, "Do not ask before applying (for CI)")
	return cmd
}

// waitPending follows a held apply until it is decided or the time ends.
func waitPending(cmd *cobra.Command, c *client.Client, id string, total time.Duration) error {
	out := cmd.OutOrStdout()
	deadline := time.Now().Add(total)
	for {
		var doc struct {
			Status    string `json:"status"`
			ReleaseID string `json:"releaseId"`
		}
		if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/v1/policy/pending/"+url.PathEscape(id), nil, &doc); err != nil {
			return err
		}
		switch doc.Status {
		case "approved", "applied":
			fmt.Fprintf(out, "Approved and applied as release %s.\n", textsafe.Clean(doc.ReleaseID))
			return nil
		case "denied":
			return &ExitError{Code: exitDenied, Msg: "an administrator denied this policy change"}
		case "expired":
			return &ExitError{Code: exitExpired, Msg: "the approval expired; apply again"}
		case "superseded":
			return &ExitError{Code: exitPolicyConflict, Msg: fmt.Sprintf("the live policy changed while this waited: run `%s` again", brand.Cmd("policy plan"))}
		}
		if !time.Now().Before(deadline) {
			return &ExitError{Code: exitPending, Msg: fmt.Sprintf("still waiting for approval; complete it with `%s`", brand.Cmd("policy apply --resume "+id+" --wait 600"))}
		}
		select {
		case <-cmd.Context().Done():
			return cmd.Context().Err()
		case <-time.After(policyPollDelay):
		}
	}
}

type policyStatus struct {
	Management    string `json:"management"`
	ActiveRelease *struct {
		ID        string `json:"id"`
		Seq       int    `json:"seq"`
		Source    string `json:"source"`
		CreatedAt string `json:"createdAt"`
	} `json:"activeRelease"`
	Repo *struct {
		Host   string `json:"host"`
		Repo   string `json:"repo"`
		Branch string `json:"branch"`
	} `json:"repo"`
	BreakGlass *struct {
		Until  string  `json:"until"`
		By     *string `json:"by"`
		Reason *string `json:"reason"`
	} `json:"breakGlass"`
	Drift struct {
		Live *struct {
			Source string `json:"source"`
			Actor  string `json:"actor"`
			At     string `json:"at"`
		} `json:"live"`
		Repo *struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"repo"`
		Integrity *struct {
			Sections []string `json:"sections"`
		} `json:"integrity"`
	} `json:"drift"`
	PendingApplies int `json:"pendingApplies"`
}

func policyStatusCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show how the policy is managed, the active release and any drift",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			var s policyStatus
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/v1/policy/status", nil, &s)
			if err != nil {
				return policyRouteError(err)
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			fmt.Fprintf(out, "Managed in: %s", textsafe.Clean(s.Management))
			if s.Repo != nil {
				fmt.Fprintf(out, " (%s@%s)", textsafe.Clean(s.Repo.Repo), textsafe.Clean(s.Repo.Branch))
			}
			if s.ActiveRelease == nil {
				fmt.Fprintln(out, "\nActive release: none")
			} else {
				fmt.Fprintf(out, "\nActive release: %s (%s, %s)\n", textsafe.Clean(s.ActiveRelease.ID), textsafe.Clean(s.ActiveRelease.Source), orDash(textsafe.Clean(s.ActiveRelease.CreatedAt)))
			}
			if d := s.Drift.Live; d != nil {
				fmt.Fprintf(out, "Drift: the live policy was changed outside a release by %s (%s) at %s\n", textsafe.Clean(d.Actor), textsafe.Clean(d.Source), textsafe.Clean(d.At))
			}
			if d := s.Drift.Repo; d != nil {
				fmt.Fprintf(out, "Drift: the repository is %s%s\n", textsafe.Clean(d.Status), reasonSuffix(d.Reason))
			}
			if d := s.Drift.Integrity; d != nil {
				fmt.Fprintf(out, "Drift: %s no longer match the signed release\n", textsafe.Clean(strings.Join(d.Sections, ", ")))
			}
			if b := s.BreakGlass; b != nil {
				who, why := "", ""
				if b.By != nil {
					who = *b.By
				}
				if b.Reason != nil {
					why = *b.Reason
				}
				fmt.Fprintf(out, "Break-glass: %s until %s%s\n", orDash(textsafe.Clean(who)), textsafe.Clean(b.Until), reasonSuffix(why))
			}
			if s.PendingApplies > 0 {
				fmt.Fprintf(out, "%d apply(ies) waiting for approval\n", s.PendingApplies)
			}
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	return cmd
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + textsafe.Clean(reason)
}

// releaseChange is one entry of the gateway's release diff.
type releaseChange struct {
	Path   string          `json:"path"`
	Kind   string          `json:"kind"`
	File   string          `json:"file,omitempty"`
	Line   int             `json:"line,omitempty"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

// reversed is the change seen from the other side: what was added was removed,
// what loosened tightened.
func (c releaseChange) reversed() releaseChange {
	c.Before, c.After = c.After, c.Before
	switch c.Kind {
	case "loosening":
		c.Kind = "tightening"
	case "tightening":
		c.Kind = "loosening"
	}
	return c
}

// fetchReleaseDiff reads the changes that moving from `from` to the release
// `to` makes, as the gateway lists them. The gateway answers for a release
// measured from another release or from the live policy; to show the move
// from the release to the live policy, the answer is turned around.
func fetchReleaseDiff(cmd *cobra.Command, c *client.Client, from, to string) ([]policyfile.Change, []byte, error) {
	reverse := to == "live"
	if reverse && from == "live" {
		return nil, nil, errors.New("name a release on one side: the live policy cannot be compared with itself")
	}
	id, against := to, from
	if reverse {
		id, against = from, to
	}
	var doc struct {
		Changes []releaseChange `json:"changes"`
	}
	raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/v1/policy/releases/"+url.PathEscape(id)+"/diff?against="+url.QueryEscape(against), nil, &doc)
	if err != nil {
		return nil, nil, unsupportedYet(policyRouteError(err), "comparing policy releases")
	}
	absent := func(r json.RawMessage) bool { return len(r) == 0 || string(r) == "null" }
	if reverse {
		for i := range doc.Changes {
			doc.Changes[i] = doc.Changes[i].reversed()
		}
		if raw, err = json.Marshal(doc); err != nil {
			return nil, nil, err
		}
	}
	var changes []policyfile.Change
	for _, ch := range doc.Changes {
		op := "changed"
		switch {
		case absent(ch.Before) && !absent(ch.After):
			op = "added"
		case !absent(ch.Before) && absent(ch.After):
			op = "removed"
		}
		change := policyfile.Change{Op: op, Kind: ch.Kind, Path: ch.Path, File: ch.File, Line: ch.Line}
		if !absent(ch.Before) {
			change.Before = string(ch.Before)
		}
		if !absent(ch.After) {
			change.After = string(ch.After)
		}
		changes = append(changes, change)
	}
	return changes, raw, nil
}

func policyDiffCmd() *cobra.Command {
	var f approvalFlags
	var live bool
	cmd := &cobra.Command{
		Use:   "diff --live",
		Short: "Show what changes from the active release to the live policy",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !live {
				return errors.New("--live is required; to compare two releases use `" + brand.Cmd("policy releases diff <a> <b>") + "`")
			}
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			var s policyStatus
			if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/v1/policy/status", nil, &s); err != nil {
				return policyRouteError(err)
			}
			if s.ActiveRelease == nil {
				return errors.New("there is no active release to compare with")
			}
			changes, raw, err := fetchReleaseDiff(cmd, c, s.ActiveRelease.ID, "live")
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			printChanges(cmd.OutOrStdout(), changes)
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().BoolVar(&live, "live", false, "Compare the live policy with the active release")
	return cmd
}

func printChanges(out io.Writer, changes []policyfile.Change) {
	if len(changes) == 0 {
		fmt.Fprintln(out, "No differences.")
		return
	}
	for _, c := range changes {
		loc := ""
		if c.File != "" {
			loc = fmt.Sprintf("  %s:%d", textsafe.Clean(c.File), c.Line)
		}
		mark := map[string]string{"added": "+", "removed": "-"}[c.Op]
		if mark == "" {
			mark = "~"
		}
		detail := ""
		if c.Before != "" || c.After != "" {
			detail = fmt.Sprintf(": %s -> %s", orDash(textsafe.Clean(c.Before)), orDash(textsafe.Clean(c.After)))
		}
		if c.Kind != "" {
			detail += "  [" + textsafe.Clean(c.Kind) + "]"
		}
		fmt.Fprintf(out, "  %s %s%s%s\n", mark, textsafe.Clean(c.Path), detail, loc)
	}
}

type releaseRow struct {
	ID               string   `json:"id"`
	Seq              int      `json:"seq"`
	Source           string   `json:"source"`
	CreatedAt        string   `json:"createdAt"`
	Active           bool     `json:"active"`
	ActorRef         *string  `json:"actorRef"`
	Reason           *string  `json:"reason"`
	ChangedSections  []string `json:"changedSections"`
	SkippedUpstreams []string `json:"skippedUpstreams"`
	RolledBackTo     *string  `json:"rolledBackTo"`
}

func strOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func policyReleasesCmd() *cobra.Command {
	var f approvalFlags
	var limit int
	var cursor string
	list := func(cmd *cobra.Command, _ []string) error {
		c, err := policyClient(cmd.Context(), f.gatewayURL)
		if err != nil {
			return err
		}
		var doc struct {
			Items      []releaseRow `json:"items"`
			NextCursor string       `json:"nextCursor"`
		}
		q := url.Values{}
		if limit > 0 {
			q.Set("limit", fmt.Sprint(limit))
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		path := "/api/v1/policy/releases"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, path, nil, &doc)
		if err != nil {
			return policyRouteError(err)
		}
		out := cmd.OutOrStdout()
		if f.jsonOut {
			printRaw(out, raw)
			return nil
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "RELEASE\tSOURCE\tAPPLIED\tBY\tACTIVE\tREASON")
		for _, r := range doc.Items {
			active := ""
			if r.Active {
				active = "yes"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", textsafe.Clean(r.ID), textsafe.Clean(r.Source), textsafe.Clean(r.CreatedAt), orDash(textsafe.Clean(strOrEmpty(r.ActorRef))), orDash(active), orDash(textsafe.Clean(strOrEmpty(r.Reason))))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		if doc.NextCursor != "" {
			fmt.Fprintf(out, "\nMore releases: --cursor %s\n", textsafe.Clean(doc.NextCursor))
		}
		return nil
	}
	cmd := &cobra.Command{Use: "releases", Short: "List, show and compare policy releases", Args: cobra.NoArgs, RunE: list}
	listCmd := &cobra.Command{Use: "list", Short: "List releases, newest first", Args: cobra.NoArgs, RunE: list}
	show := &cobra.Command{
		Use:   "show <id>",
		Short: "Show one release with where it came from",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Release releaseRow `json:"release"`
			}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/v1/policy/releases/"+url.PathEscape(args[0]), nil, &doc)
			if err != nil {
				return policyRouteError(err)
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			r := doc.Release
			fmt.Fprintf(out, "Release %s (#%d): %s, applied %s by %s\n", textsafe.Clean(r.ID), r.Seq, textsafe.Clean(r.Source), textsafe.Clean(r.CreatedAt), orDash(textsafe.Clean(strOrEmpty(r.ActorRef))))
			if r.Reason != nil && *r.Reason != "" {
				fmt.Fprintf(out, "  reason: %s\n", textsafe.Clean(*r.Reason))
			}
			if len(r.ChangedSections) > 0 {
				fmt.Fprintf(out, "  changed: %s\n", textsafe.Clean(strings.Join(r.ChangedSections, ", ")))
			}
			if r.RolledBackTo != nil {
				fmt.Fprintf(out, "  rolled back to %s\n", textsafe.Clean(*r.RolledBackTo))
			}
			fmt.Fprintf(out, "  active: %t\n", r.Active)
			return nil
		},
	}
	diff := &cobra.Command{
		Use:   "diff <a> <b>",
		Short: "Show what changes in moving from release a to release b",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			changes, raw, err := fetchReleaseDiff(cmd, c, args[0], args[1])
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			printChanges(cmd.OutOrStdout(), changes)
			return nil
		},
	}
	cmd.AddCommand(listCmd, show, diff)
	f.bind(cmd, "Print the response body unchanged")
	cmd.PersistentFlags().AddFlagSet(cmd.Flags())
	cmd.Flags().IntVar(&limit, "limit", 0, "Most releases to list (1 to 200)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue after this cursor")
	listCmd.Flags().AddFlagSet(cmd.Flags())
	return cmd
}

func policyRollbackCmd() *cobra.Command {
	var f approvalFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   "rollback <release>",
		Short: "Apply an earlier release again as a new release (needs a passkey confirmation)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentPolicy(brand.Cmd("policy rollback")); err != nil {
				return err
			}
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			if err := confirmOrYes(cmd, yes, fmt.Sprintf("Roll the policy back to release %s?", textsafe.Clean(args[0]))); err != nil {
				return err
			}
			r, err := gatewayExchange(cmd.Context(), c, http.MethodPost, "/api/v1/policy/releases/"+url.PathEscape(args[0])+"/rollback", map[string]any{}, nil)
			if err != nil {
				return err
			}
			if !r.ok() {
				return policyFailure(cmd.ErrOrStderr(), r)
			}
			var res struct {
				Changed bool `json:"changed"`
				Release struct {
					ID string `json:"id"`
				} `json:"release"`
				SkippedUpstreams []string `json:"skippedUpstreams"`
			}
			_ = json.Unmarshal(r.Body, &res)
			out := cmd.OutOrStdout()
			if !res.Changed {
				fmt.Fprintln(out, "Nothing to roll back: the live policy already matches that release.")
				return nil
			}
			fmt.Fprintf(out, "Rolled back as release %s.\n", textsafe.Clean(res.Release.ID))
			if len(res.SkippedUpstreams) > 0 {
				fmt.Fprintf(out, "Left out, because they were deleted since: %s\n", textsafe.Clean(strings.Join(res.SkippedUpstreams, ", ")))
			}
			return nil
		},
	}
	f.bind(cmd, "Unused")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Roll back without asking")
	return cmd
}

func policyFreezeCmd() *cobra.Command {
	var f approvalFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   "freeze",
		Short: "Set every write, destructive and outward action to off for agents (needs a passkey confirmation)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := refuseAgentPolicy(brand.Cmd("policy freeze")); err != nil {
				return err
			}
			c, err := policyClient(cmd.Context(), f.gatewayURL)
			if err != nil {
				return err
			}
			if err := confirmOrYes(cmd, yes, "Freeze all agent writes? Nothing is undone automatically; a policy apply lifts it."); err != nil {
				return err
			}
			r, err := gatewayExchange(cmd.Context(), c, http.MethodPost, "/api/v1/policy/freeze", map[string]any{}, nil)
			if err != nil {
				return err
			}
			if !r.ok() {
				return policyFailure(cmd.ErrOrStderr(), r)
			}
			var res struct {
				Changed bool `json:"changed"`
			}
			_ = json.Unmarshal(r.Body, &res)
			if !res.Changed {
				fmt.Fprintln(cmd.OutOrStdout(), "Already frozen. Agents can read; every write is off.")
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Frozen. Agents can read; every write is off.")
			return nil
		},
	}
	f.bind(cmd, "Unused")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Freeze without asking")
	return cmd
}
