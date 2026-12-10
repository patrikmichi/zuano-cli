package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/catalogimport"
	"github.com/patrikmichi/zuano-cli/internal/config"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

const connectorsAPI = "/api/v1/connectors"

var riskClasses = map[string]bool{"read": true, "write": true, "destructive": true, "outward": true}

// importOperation is one operation of an API description, as the gateway
// reads and classifies it.
type importOperation struct {
	Selector      string   `json:"selector"`
	Tool          string   `json:"tool"`
	Method        string   `json:"method"`
	Path          string   `json:"path"`
	Summary       string   `json:"summary"`
	Risk          string   `json:"risk"`
	Reasons       []string `json:"reasons"`
	ReadCandidate bool     `json:"read_candidate"`
	Flagged       bool     `json:"flagged"`
	Suggested     bool     `json:"suggested"`
}

// slugOf makes a connector slug (2 to 30 characters) from an API's title.
func slugOf(title string) string {
	slug := strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 30 {
		slug = strings.Trim(slug[:30], "-")
	}
	return slug
}

func connectorsImportCmd() *cobra.Command {
	var f approvalFlags
	var format, slug, authConfig, endpoint string
	var list, suggest, publish bool
	var ops []string
	var risks []string
	cmd := &cobra.Command{
		Use:   "import <file|url>",
		Short: "Turn an API description into a connector draft",
		Long: `Reads an API description (OpenAPI 3, Swagger 2, a Postman collection, a GraphQL
schema or introspection, or a Google discovery document) and has the gateway
make a draft connector from the operations you choose. The gateway classifies
each operation by risk (read, write, destructive or outward) and a person
reviews them; --risk overrides one with a reason.

  --list      show the operations and stop
  --ops a,b   take these operations
  --suggest   take the ones the gateway suggests

A URL is fetched by the gateway, not by this machine. The draft does nothing
until it is published, and --publish is refused in an agent session (exit 10);
in a strict organisation it asks for a passkey.

Exit status: 60 the description is not valid, 61 its format is not supported,
62 the slug or version is taken, 63 the draft fails the quality checks.`,
		Example: `  zuano connectors import petstore.yaml --list
  zuano connectors import https://api.example.com/openapi.json --suggest --slug example --publish`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !list && !suggest && len(ops) == 0 {
				return errors.New("choose what to import: --list to see the operations, --ops a,b or --suggest")
			}
			if publish {
				if config.AgentMode() {
					return &ExitError{Code: exitDenied, Msg: "agent_not_allowed: publishing a connector is for a person; it is refused while ZUANO_AGENT is set"}
				}
				if list {
					return errors.New("--publish cannot be combined with --list")
				}
			}
			if authConfig != "" {
				return &ExitError{Code: 1, Msg: "this gateway attaches credentials to a connector after it is drafted, not through an auth config: give them in the dashboard under the connector"}
			}
			riskOverrides, err := parseRiskOverrides(risks)
			if err != nil {
				return err
			}
			if format != "auto" && !catalogimport.Valid(format) {
				return fmt.Errorf("--format must be auto or one of %s", strings.Join(catalogimport.Formats, ", "))
			}
			source := map[string]any{}
			if u, err := url.Parse(args[0]); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				if u.User != nil || u.Host == "" {
					return errors.New("the URL must not carry credentials")
				}
				source["url"] = args[0]
			} else {
				text, _, err := readAPIDescription(args[0], format)
				if err != nil {
					return err
				}
				source["text"] = text
			}
			if endpoint != "" {
				source["endpoint"] = endpoint
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var imp struct {
				Format     string            `json:"format"`
				Title      string            `json:"title"`
				Servers    []string          `json:"servers"`
				Operations []importOperation `json:"operations"`
				Warnings   []string          `json:"warnings"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodPost, connectorsAPI+"/import", source, &imp)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if list {
				if f.jsonOut {
					printRaw(out, raw)
					return nil
				}
				fmt.Fprintf(out, "%s from %s: %d operation(s)\n", textsafe.Clean(imp.Title), textsafe.Clean(imp.Format), len(imp.Operations))
				var rows [][]string
				for _, o := range imp.Operations {
					note := textsafe.Clean(o.Summary)
					if o.Suggested {
						note = "(suggested) " + note
					}
					if o.Flagged {
						note = "(flagged for review) " + note
					}
					rows = append(rows, []string{o.Selector, strings.ToUpper(o.Method) + " " + o.Path, orDash(o.Risk), note})
				}
				printRows(out, []string{"SELECTOR", "OPERATION", "RISK", "SUMMARY"}, rows)
				printWarnings(out, imp.Warnings)
				fmt.Fprintf(out, "\nChoose with `%s`.\n", brand.Cmd("connectors import <file> --ops a,b"))
				return nil
			}
			var selection []string
			byTool := map[string]importOperation{}
			for _, o := range imp.Operations {
				byTool[o.Selector] = o
				if suggest && o.Suggested {
					selection = append(selection, o.Selector)
				}
			}
			if !suggest {
				for _, want := range ops {
					if _, ok := byTool[want]; !ok {
						return fmt.Errorf("the description has no operation %q; list them with --list", textsafe.Clean(want))
					}
				}
				selection = ops
			}
			if len(selection) == 0 {
				return errors.New("no operation was selected")
			}
			if slug == "" {
				slug = slugOf(imp.Title)
			}
			if len(slug) < 2 {
				return errors.New("--slug is required: the description has no title to make one from")
			}
			draft := map[string]any{"source": source, "slug": slug, "selection": selection}
			if len(riskOverrides) > 0 {
				draft["riskOverrides"] = riskOverrides
			}
			var created struct {
				Slug    string `json:"slug"`
				Version int    `json:"version"`
				Summary struct {
					Tools int            `json:"tools"`
					Risk  map[string]int `json:"risk"`
					Auth  string         `json:"auth"`
				} `json:"summary"`
				Warnings []string `json:"warnings"`
			}
			raw, err = builderRequest(cmd, c, f.jsonOut, http.MethodPost, connectorsAPI+"/drafts", draft, &created)
			if err != nil {
				return err
			}
			draftPath := connectorsAPI + "/drafts/" + url.PathEscape(created.Slug)
			if !f.jsonOut {
				fmt.Fprintf(out, "Draft %s version %d: %d tool(s), auth %s\n", textsafe.Clean(created.Slug), created.Version, created.Summary.Tools, orDash(textsafe.Clean(created.Summary.Auth)))
				var rows [][]string
				for _, sel := range selection {
					o := byTool[sel]
					risk := o.Risk
					if ov, ok := riskOverrides[o.Tool].(map[string]any); ok {
						risk = fmt.Sprint(ov["risk"]) + " (set by you)"
					}
					rows = append(rows, []string{orDash(o.Tool), risk, strings.ToUpper(o.Method) + " " + o.Path})
				}
				printRows(out, []string{"TOOL", "RISK", "OPERATION"}, rows)
				printWarnings(out, append(imp.Warnings, created.Warnings...))
			}
			// The quality gate answers on the preview; a draft that fails it ends with its own status.
			if _, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, draftPath+"/preview", nil, nil); err != nil {
				return err
			}
			if publish {
				var res struct {
					Slug    string `json:"slug"`
					Version int    `json:"version"`
				}
				pubRaw, err := builderRequest(cmd, c, f.jsonOut, http.MethodPost, draftPath+"/publish", map[string]any{"version": created.Version}, &res)
				if err != nil {
					return err
				}
				if f.jsonOut {
					printRaw(out, pubRaw)
				} else {
					fmt.Fprintf(out, "Published %s version %d\n", textsafe.Clean(res.Slug), res.Version)
				}
				return nil
			}
			if f.jsonOut {
				printRaw(out, raw)
			} else {
				fmt.Fprintf(out, "\nNothing is published yet: `%s` when the tools and their risk look right.\n", brand.Cmd("connectors publish "+created.Slug))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().StringVar(&format, "format", "auto", "auto, "+strings.Join(catalogimport.Formats, ", "))
	cmd.Flags().BoolVar(&list, "list", false, "Show the operations and stop")
	cmd.Flags().StringSliceVar(&ops, "ops", nil, "Operations to take, by id (comma-separated)")
	cmd.Flags().BoolVar(&suggest, "suggest", false, "Take the operations the gateway suggests")
	cmd.Flags().StringVar(&slug, "slug", "", "Slug for the connector")
	cmd.Flags().StringArrayVar(&risks, "risk", nil, "tool=class:reason overrides an operation's risk class; repeatable")
	cmd.Flags().StringVar(&authConfig, "auth-config", "", "Not supported by this gateway: credentials are given after the draft is made")
	cmd.Flags().StringVar(&endpoint, "endpoint", "", "Where GraphQL operations are posted; introspection does not carry it")
	cmd.Flags().BoolVar(&publish, "publish", false, "Publish the draft")
	return cmd
}

func printWarnings(w io.Writer, warnings []string) {
	for _, s := range warnings {
		fmt.Fprintf(w, "warning: %s\n", textsafe.Strict(s))
	}
}

func parseRiskOverrides(list []string) (map[string]any, error) {
	out := map[string]any{}
	for _, r := range list {
		tool, rest, ok := strings.Cut(r, "=")
		class, reason, ok2 := strings.Cut(rest, ":")
		if !ok || !ok2 || tool == "" || len(strings.TrimSpace(reason)) < 10 || !riskClasses[class] {
			return nil, fmt.Errorf("--risk %q must be tool=class:reason with class read, write, destructive or outward and a reason of at least 10 characters", textsafe.Clean(r))
		}
		out[tool] = map[string]any{"risk": class, "reason": strings.TrimSpace(reason)}
	}
	return out, nil
}

// readAPIDescription reads a description from a file, checks it is one the
// gateway can import and returns it with its format.
func readAPIDescription(path, format string) (text, detected string, err error) {
	fh, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer fh.Close()
	raw, err := io.ReadAll(io.LimitReader(fh, catalogimport.MaxSize+1))
	if err != nil {
		return "", "", err
	}
	if len(raw) > catalogimport.MaxSize {
		return "", "", fmt.Errorf("%s is larger than %d MiB", textsafe.Clean(path), catalogimport.MaxSize>>20)
	}
	detected, err = catalogimport.Detect(raw)
	switch {
	case errors.Is(err, catalogimport.ErrUnsupported):
		return "", "", &ExitError{Code: exitSpecUnsupported, Msg: textsafe.Clean(path) + ": " + err.Error()}
	case err != nil && format == "auto":
		return "", "", &ExitError{Code: exitSpecInvalid, Msg: textsafe.Clean(path) + ": " + err.Error()}
	case err != nil:
		detected = format
	}
	if format != "auto" && detected != format {
		return "", "", &ExitError{Code: exitSpecInvalid, Msg: fmt.Sprintf("%s looks like %s, not %s", textsafe.Clean(path), detected, format)}
	}
	return string(raw), detected, nil
}

func connectorsListCmd() *cobra.Command {
	var f approvalFlags
	var cursor string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List your organisation's custom connectors",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Connectors []struct {
					Slug           string `json:"slug"`
					Service        string `json:"service"`
					Status         string `json:"status"`
					CurrentVersion *int   `json:"current_version"`
					Spec           struct {
						Kind string `json:"kind"`
						URL  string `json:"url"`
					} `json:"spec"`
					UpdatedAt string `json:"updated_at"`
				} `json:"connectors"`
				NextCursor *string `json:"next_cursor"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, withQuery(connectorsAPI+"/drafts", map[string]string{"cursor": cursor}), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(doc.Connectors) == 0 {
				fmt.Fprintf(out, "No custom connectors. Make one with `%s`.\n", brand.Cmd("connectors import <file|url> --list"))
				return nil
			}
			var rows [][]string
			for _, i := range doc.Connectors {
				version := "-"
				if i.CurrentVersion != nil {
					version = fmt.Sprintf("v%d", *i.CurrentVersion)
				}
				rows = append(rows, []string{i.Slug, i.Service, version, i.Status, orDash(i.Spec.Kind), orDash(i.UpdatedAt)})
			}
			printRows(out, []string{"SLUG", "SERVICE", "PUBLISHED", "STATUS", "FROM", "UPDATED"}, rows)
			if doc.NextCursor != nil && *doc.NextCursor != "" {
				fmt.Fprintf(out, "\nMore: --cursor %s\n", textsafe.Clean(*doc.NextCursor))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the list as JSON")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue from a previous page")
	return cmd
}

func connectorSlug(arg string) (string, error) {
	if arg == "" || strings.ContainsAny(arg, "/?#%: \t\n") {
		return "", fmt.Errorf("%q is not a connector slug", textsafe.Clean(arg))
	}
	return arg, nil
}

func connectorsShowCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "show <slug>",
		Short: "Show a custom connector and its tools",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			slug, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Connector struct {
					Slug           string `json:"slug"`
					Service        string `json:"service"`
					Status         string `json:"status"`
					CurrentVersion *int   `json:"current_version"`
				} `json:"connector"`
				Latest *struct {
					Version     int            `json:"version"`
					State       string         `json:"state"`
					Selection   []string       `json:"selection"`
					Warnings    []string       `json:"warnings"`
					RiskOver    map[string]any `json:"risk_overrides"`
					PublishedAt *string        `json:"published_at"`
				} `json:"latest"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, connectorsAPI+"/drafts/"+url.PathEscape(slug), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			cn := doc.Connector
			published := "none"
			if cn.CurrentVersion != nil {
				published = fmt.Sprintf("v%d", *cn.CurrentVersion)
			}
			fmt.Fprintf(out, "%s (%s) %s, published %s\n", textsafe.Clean(cn.Slug), textsafe.Clean(cn.Service), textsafe.Clean(cn.Status), published)
			if l := doc.Latest; l != nil {
				fmt.Fprintf(out, "Newest version v%d (%s): %d operation(s) selected", l.Version, textsafe.Clean(l.State), len(l.Selection))
				if len(l.RiskOver) > 0 {
					fmt.Fprintf(out, ", %d risk override(s)", len(l.RiskOver))
				}
				fmt.Fprintln(out)
				printWarnings(out, l.Warnings)
			}
			return nil
		},
	}
	f.bind(cmd, "Print the connector as JSON")
	return cmd
}

func connectorsVersionsCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "versions <slug>",
		Short: "List the versions of a custom connector",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			slug, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				CurrentVersion *int `json:"current_version"`
				Versions       []struct {
					Version     int     `json:"version"`
					State       string  `json:"state"`
					CreatedAt   string  `json:"created_at"`
					PublishedBy *string `json:"published_by"`
				} `json:"versions"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, connectorsAPI+"/drafts/"+url.PathEscape(slug)+"/versions", nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			var rows [][]string
			for _, v := range doc.Versions {
				state := v.State
				if doc.CurrentVersion != nil && *doc.CurrentVersion == v.Version {
					state += " (live)"
				}
				by := ""
				if v.PublishedBy != nil {
					by = *v.PublishedBy
				}
				rows = append(rows, []string{fmt.Sprintf("v%d", v.Version), state, v.CreatedAt, orDash(by)})
			}
			printRows(out, []string{"VERSION", "STATE", "WHEN", "PUBLISHED BY"}, rows)
			return nil
		},
	}
	f.bind(cmd, "Print the versions as JSON")
	return cmd
}

func connectorsPublishCmd() *cobra.Command {
	var f approvalFlags
	var version int
	cmd := &cobra.Command{
		Use:   "publish <slug>",
		Short: "Publish the draft of a custom connector",
		Long: `Makes the newest version of the connector's draft (or --version) the one calls
use. Refused in an agent session (exit 10); a strict organisation asks for a
passkey, and a version that declares less data than the live one always does.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if config.AgentMode() {
				return &ExitError{Code: exitDenied, Msg: "agent_not_allowed: publishing a connector is for a person; it is refused while ZUANO_AGENT is set"}
			}
			slug, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			body := map[string]any{}
			if version > 0 {
				body["version"] = version
			}
			var res struct {
				Slug    string `json:"slug"`
				Version int    `json:"version"`
				Tools   int    `json:"tools"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodPost, connectorsAPI+"/drafts/"+url.PathEscape(slug)+"/publish", body, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Published %s version %d (%d tool(s))\n", textsafe.Clean(res.Slug), res.Version, res.Tools)
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().IntVar(&version, "version", 0, "The version to publish (default: the newest)")
	return cmd
}

func connectorsDisableCmd() *cobra.Command {
	var f approvalFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   "disable <slug>",
		Short: "Disable a custom connector: its tools stop being offered",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			slug, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			if err := confirmOrYes(cmd, yes, fmt.Sprintf("Disable connector %s? Its tools stop being offered.", textsafe.Clean(slug))); err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			if _, err := builderRequest(cmd, c, f.jsonOut, http.MethodPut, connectorsAPI+"/drafts/"+url.PathEscape(slug)+"/status", map[string]any{"enabled": false}, nil); err != nil {
				return err
			}
			if !f.jsonOut {
				fmt.Fprintf(cmd.OutOrStdout(), "Disabled %s\n", textsafe.Clean(slug))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Disable without asking")
	return cmd
}

func connectorsExportCmd() *cobra.Command {
	var f approvalFlags
	var outFile string
	var version int
	cmd := &cobra.Command{
		Use:   "export <slug>",
		Short: "Export a custom connector as JSON; secrets are never in it",
		Long: `Prints the connector, the version exported and its definition. Anything that
looks like a credential has been left out by the gateway; the paths it removed
are listed on standard error.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			slug, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			path := connectorsAPI + "/drafts/" + url.PathEscape(slug) + "/export"
			if cmd.Flags().Changed("version") {
				if version < 1 {
					return errors.New("--version must be 1 or more")
				}
				path += "?version=" + strconv.Itoa(version)
			}
			var doc struct {
				Redacted []struct {
					Path   string `json:"path"`
					Reason string `json:"reason"`
				} `json:"redacted"`
			}
			raw, err := builderRequest(cmd, c, true, http.MethodGet, path, nil, &doc)
			if err != nil {
				return err
			}
			for _, r := range doc.Redacted {
				fmt.Fprintf(cmd.ErrOrStderr(), "left out %s (%s)\n", textsafe.Clean(r.Path), textsafe.Clean(r.Reason))
			}
			if outFile == "" {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			if err := os.WriteFile(outFile, append(raw, '\n'), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s\n", outFile)
			return nil
		},
	}
	f.bind(cmd, "Unused: the connector is always JSON")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().StringVar(&outFile, "out", "", "Write to a file instead of the terminal")
	cmd.Flags().IntVar(&version, "version", 0, "A version other than the newest")
	return cmd
}
