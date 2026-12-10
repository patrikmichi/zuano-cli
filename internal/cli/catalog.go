package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

const catalogAPI = "/api/v1/catalog"

// CatalogCmd returns `zuano catalog`: one view of the services an agent can
// use, whether built in, written by your organisation, federated from another
// vendor's catalog or mirrored from the MCP registry.
func CatalogCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "catalog",
		Short: "Browse services from every source, add a vendor's catalog, install from the MCP registry",
		Long: `The catalog shows each service once, with the sources that offer it: native
(built in), custom (your organisation's own), federated (another vendor's
catalog, such as Composio or Zapier, reached through the gateway) and registry
(servers from the MCP registry). Connecting a federated app or installing a
registry server brings in tools nobody here reviewed, so each is pinned and
classified by risk first, and a person approves that in the browser.

Credentials are given as JSON on standard input, never in a flag. An agent
session cannot add a federated catalog or install from the registry (exit 10).`,
	}
	cmd.AddCommand(catalogSearchCmd(), catalogShowCmd(), catalogFederatedCmd(), catalogRegistryCmd())
	return cmd
}

// catalogSource is one source's chip on a service card, as the gateway sends it.
type catalogSource struct {
	Source    string `json:"source"`
	Label     string `json:"label"`
	State     string `json:"state"`
	Action    string `json:"action"`
	ToolCount int    `json:"toolCount"`
	Badge     string `json:"badge"`
}

// catalogItem is a service card: one service with every source that offers it.
type catalogItem struct {
	Key       string          `json:"key"`
	Name      string          `json:"name"`
	Category  string          `json:"category"`
	Summary   string          `json:"summary"`
	Sources   []catalogSource `json:"sources"`
	Preferred *string         `json:"preferred"`
}

func (c catalogItem) preferred() string {
	if c.Preferred == nil {
		return ""
	}
	return *c.Preferred
}

// catalogSourceKinds are the sources the gateway lists a service under.
var catalogSourceKinds = []string{"native", "custom", "composio", "pipedream", "zapier", "arcade", "registry"}

func catalogSearchCmd() *cobra.Command {
	var f approvalFlags
	var source, cursor string
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Find a service",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if source != "" && !slices.Contains(catalogSourceKinds, source) {
				return fmt.Errorf("--source must be one of %s", strings.Join(catalogSourceKinds, ", "))
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Cards      []catalogItem `json:"cards"`
				Total      int           `json:"total"`
				NextCursor *string       `json:"next_cursor"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, withQuery(catalogAPI+"/browse", map[string]string{"q": args[0], "source": source, "cursor": cursor}), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(doc.Cards) == 0 {
				fmt.Fprintln(out, "No service matches.")
				return nil
			}
			var rows [][]string
			for _, it := range doc.Cards {
				var srcs []string
				for _, s := range it.Sources {
					srcs = append(srcs, s.Source)
				}
				rows = append(rows, []string{it.Key, it.Name, strings.Join(srcs, ", "), orDash(it.preferred())})
			}
			printRows(out, []string{"SERVICE", "NAME", "SOURCES", "PREFERRED"}, rows)
			if doc.NextCursor != nil && *doc.NextCursor != "" {
				fmt.Fprintf(out, "\nMore: --cursor %s\n", textsafe.Clean(*doc.NextCursor))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the results as JSON")
	cmd.Flags().StringVar(&source, "source", "", "Only this source: native, custom, composio, pipedream, zapier, arcade or registry")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue from a previous page")
	return cmd
}

func catalogShowCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "show <service>",
		Short: "Show a service with every source that offers it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Service catalogItem `json:"service"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, catalogAPI+"/services/"+url.PathEscape(key), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			s := doc.Service
			fmt.Fprintf(out, "%s (%s)\n%s\n", textsafe.Strict(s.Name), textsafe.Clean(s.Key), textsafe.Strict(s.Summary))
			for _, src := range s.Sources {
				mark := " "
				if src.Source == s.preferred() {
					mark = "*"
				}
				fmt.Fprintf(out, " %s %-10s %3d tool(s)  %-9s %s\n", mark, textsafe.Clean(src.Source), src.ToolCount, textsafe.Clean(src.State), textsafe.Strict(src.Label))
			}
			if s.preferred() != "" {
				fmt.Fprintf(out, "(* preferred source)\n")
			}
			return nil
		},
	}
	f.bind(cmd, "Print the service as JSON")
	return cmd
}

func catalogFederatedCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "federated",
		Short: "Another vendor's catalog, reached through the gateway",
		Long: `Adding a vendor's catalog verifies the credential you give; enabling its apps
provisions them and discovers their tools. Every tool is pinned and classified
by risk, and a person reviews and accepts them in the browser with a passkey
('review' opens that page).`,
	}
	cmd.AddCommand(fedListCmd(), fedShowCmd(), fedAddCmd(), fedEnableCmd(), fedReviewCmd())
	return cmd
}

var vendorName = regexp.MustCompile(`^(composio|pipedream|zapier|arcade)$`)

func fedPath(id string, rest ...string) string {
	return catalogAPI + "/federated/" + url.PathEscape(id) + strings.Join(rest, "")
}

// fedCatalog is a vendor catalog as the gateway describes it.
type fedCatalog struct {
	ID             string `json:"id"`
	Vendor         string `json:"vendor"`
	CredentialMode string `json:"credential_mode"`
	Status         string `json:"status"`
	ErrorCode      string `json:"error_code"`
	SharedNote     string `json:"shared_note"`
	CostNote       string `json:"cost_note"`
	Apps           []struct {
		VendorApp        string `json:"vendor_app"`
		UpstreamID       string `json:"upstream_id"`
		Enabled          bool   `json:"enabled"`
		CanonicalService string `json:"canonical_service"`
	} `json:"apps"`
}

func fedListCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the federated catalogs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Catalogs []fedCatalog `json:"catalogs"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, catalogAPI+"/federated", nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(doc.Catalogs) == 0 {
				fmt.Fprintf(out, "No federated catalogs. Add one with `%s`.\n", brand.Cmd("catalog federated add <vendor> --credential-stdin"))
				return nil
			}
			var rows [][]string
			for _, i := range doc.Catalogs {
				enabled := 0
				for _, a := range i.Apps {
					if a.Enabled {
						enabled++
					}
				}
				rows = append(rows, []string{i.ID, i.Vendor, orDash(i.CredentialMode), orDash(i.Status), fmt.Sprint(enabled)})
			}
			printRows(out, []string{"ID", "VENDOR", "CREDENTIALS", "STATUS", "APPS ENABLED"}, rows)
			return nil
		},
	}
	f.bind(cmd, "Print the list as JSON")
	return cmd
}

func fedShowCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show a federated catalog and its apps",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Catalog fedCatalog `json:"catalog"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, fedPath(id), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			d := doc.Catalog
			fmt.Fprintf(out, "%s  %s, credentials %s, status %s\n", textsafe.Clean(d.ID), textsafe.Clean(d.Vendor), orDash(textsafe.Clean(d.CredentialMode)), orDash(textsafe.Clean(d.Status)))
			if d.ErrorCode != "" {
				fmt.Fprintf(out, "Problem: %s\n", textsafe.Clean(d.ErrorCode))
			}
			if d.SharedNote != "" {
				fmt.Fprintln(out, textsafe.Strict(d.SharedNote))
			}
			if d.CostNote != "" {
				fmt.Fprintln(out, textsafe.Strict(d.CostNote))
			}
			var rows [][]string
			for _, a := range d.Apps {
				state := "off"
				if a.Enabled {
					state = "enabled"
				}
				rows = append(rows, []string{a.VendorApp, state, orDash(a.CanonicalService)})
			}
			if len(rows) > 0 {
				printRows(out, []string{"APP", "STATE", "SERVICE"}, rows)
			}
			return nil
		},
	}
	f.bind(cmd, "Print the catalog as JSON")
	return cmd
}

func fedAddCmd() *cobra.Command {
	var f approvalFlags
	var perUser, fromStdin bool
	var fromFile string
	cmd := &cobra.Command{
		Use:   "add <vendor> --credential-stdin",
		Short: "Add a vendor's catalog",
		Long: `Reads the vendor credential as a JSON object from standard input
(--credential-stdin) or a file (--from-file), never from a flag, and has the
gateway verify it. With --per-user each member connects with their own account
at the vendor instead of one shared credential. Refused in an agent session
(exit 10, agent_not_allowed).`,
		Example: `  echo '{"api_key":"..."}' | zuano catalog federated add composio --credential-stdin --per-user`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentChange(brand.Cmd("catalog federated add")); err != nil {
				return err
			}
			if !vendorName.MatchString(args[0]) {
				return fmt.Errorf("%q is not a vendor: use composio, pipedream, zapier or arcade", textsafe.Clean(args[0]))
			}
			if !fromStdin && fromFile == "" {
				return errors.New("give the credential with --credential-stdin or --from-file")
			}
			creds, err := readJSONInput(cmd, fromFile, "the credential")
			if err != nil {
				return err
			}
			mode := "shared"
			if perUser {
				mode = "per_user"
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Catalog struct {
					ID string `json:"id"`
				} `json:"catalog"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodPost, catalogAPI+"/federated", map[string]any{"vendor": args[0], "credentials": creds, "credential_mode": mode}, &doc)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Added %s as %s (credential verified, not shown).\nPick its apps with `%s`.\n", textsafe.Clean(args[0]), textsafe.Clean(doc.Catalog.ID), brand.Cmd("catalog federated enable "+doc.Catalog.ID+" <app>..."))
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().BoolVar(&fromStdin, "credential-stdin", false, "Read the credential as JSON from standard input")
	cmd.Flags().StringVar(&fromFile, "from-file", "", "JSON file with the credential")
	cmd.Flags().BoolVar(&perUser, "per-user", false, "Each member connects with their own account at the vendor")
	return cmd
}

func fedEnableCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "enable <id> <app>...",
		Short: "Enable apps of a federated catalog",
		Long:  "Provisions the apps and discovers their tools. The tools stay hidden until they are reviewed and accepted in the browser (`zuano catalog federated review`).",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			var apps []map[string]string
			for _, a := range args[1:] {
				if a == "" || len(a) > 120 {
					return errors.New("an app name is empty or too long")
				}
				apps = append(apps, map[string]string{"vendor_app": a})
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			r, err := gatewayExchange(cmd.Context(), c, http.MethodPost, fedPath(id, "/apps"), map[string]any{"apps": apps}, nil)
			if err != nil {
				return err
			}
			// 422 means no app could be enabled; the answer still says why, per app.
			var res struct {
				Apps []struct {
					VendorApp string `json:"vendor_app"`
					Status    string `json:"status"`
					Code      string `json:"code"`
					Message   string `json:"message"`
				} `json:"apps"`
			}
			if !r.ok() && r.Status != http.StatusUnprocessableEntity {
				return r.failure()
			}
			_ = json.Unmarshal(r.Body, &res)
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, r.Body)
			} else {
				for _, a := range res.Apps {
					line := fmt.Sprintf("  %-24s %s", textsafe.Clean(a.VendorApp), orDash(textsafe.Clean(a.Status)))
					if a.Message != "" {
						line += ": " + textsafe.Clean(a.Message)
					}
					fmt.Fprintln(out, line)
				}
			}
			enabled := 0
			for _, a := range res.Apps {
				if a.Status == "enabled" {
					enabled++
				}
			}
			if enabled == 0 {
				return &ExitError{Code: 1, Msg: "no app was enabled"}
			}
			if !f.jsonOut {
				fmt.Fprintf(out, "Enabled %d app(s). Review their tools with `%s`.\n", enabled, brand.Cmd("catalog federated review "+id))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	return cmd
}

func fedReviewCmd() *cobra.Command {
	var f approvalFlags
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "review <id>",
		Short: "Open the page where the tools and their risk are accepted",
		Long:  "Accepting a vendor's tools and what risk each carries is decided in the browser with a passkey; this only opens the page. Refused in an agent session.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentDecision(brand.Cmd("catalog federated review")); err != nil {
				return err
			}
			id, err := connectorSlug(args[0])
			if err != nil {
				return err
			}
			if c, err := approvalsClient(f.gatewayURL); err == nil {
				var review struct {
					Counts struct {
						Total       int `json:"total"`
						NeedsReview int `json:"needs_review"`
						Pending     int `json:"pending"`
						Pinned      int `json:"pinned"`
					} `json:"counts"`
				}
				if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, fedPath(id, "/review?limit=1"), nil, &review); err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%d tool(s): %d pending, %d pinned, %d need a closer look.\n", review.Counts.Total, review.Counts.Pending, review.Counts.Pinned, review.Counts.NeedsReview)
				}
			}
			if c, err := approvalsClient(f.gatewayURL); err == nil {
				var review struct {
					Counts struct {
						Total       int `json:"total"`
						NeedsReview int `json:"needs_review"`
						Pending     int `json:"pending"`
						Pinned      int `json:"pinned"`
					} `json:"counts"`
				}
				if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, fedPath(id, "/review?limit=1"), nil, &review); err == nil {
					fmt.Fprintf(cmd.OutOrStdout(), "%d tool(s): %d pending, %d pinned, %d need a closer look.\n", review.Counts.Total, review.Counts.Pending, review.Counts.Pinned, review.Counts.NeedsReview)
				}
			}
			return openDecisionPage(cmd, f.gatewayURL, "/catalog/federated/"+url.PathEscape(id), noBrowser, "Review and accept the tools there")
		},
	}
	f.bind(cmd, "Unused: the command only opens a page")
	_ = cmd.Flags().MarkHidden("json")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Print the link instead of opening a browser")
	return cmd
}

func catalogRegistryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registry",
		Short: "Servers from the MCP registry",
	}
	cmd.AddCommand(regSearchCmd(), regShowCmd(), regInstallCmd())
	return cmd
}

// registryServer is a mirrored registry entry as the gateway lists it. The
// remotes are counts: the gateway installs from them but does not hand out
// their addresses.
type registryServer struct {
	SourceID          string `json:"source_id"`
	Name              string `json:"name"`
	Version           string `json:"version"`
	Status            string `json:"status"`
	Title             string `json:"title"`
	Description       string `json:"description"`
	Remotes           int    `json:"remotes"`
	InstallableRemote int    `json:"installable_remotes"`
	Packages          []struct {
		RegistryType string `json:"registry_type"`
		Identifier   string `json:"identifier"`
		Version      string `json:"version"`
	} `json:"packages"`
}

// registryEntries searches the mirrored registry for q and returns the
// entries whose name is exactly name, when name is set.
func registryEntries(cmd *cobra.Command, c *client.Client, jsonOut bool, q, source, cursor string) ([]registryServer, string, []byte, error) {
	var doc struct {
		Servers    []registryServer `json:"servers"`
		NextCursor *string          `json:"next_cursor"`
	}
	raw, err := builderRequest(cmd, c, jsonOut, http.MethodGet, withQuery(catalogAPI+"/registry", map[string]string{"q": q, "source": source, "cursor": cursor}), nil, &doc)
	if err != nil {
		return nil, "", nil, err
	}
	next := ""
	if doc.NextCursor != nil {
		next = *doc.NextCursor
	}
	return doc.Servers, next, raw, nil
}

func regSearchCmd() *cobra.Command {
	var f approvalFlags
	var source, cursor string
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Search the registry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			servers, next, raw, err := registryEntries(cmd, c, f.jsonOut, args[0], source, cursor)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(servers) == 0 {
				fmt.Fprintln(out, "No registry server matches.")
				return nil
			}
			var rows [][]string
			for _, s := range servers {
				rows = append(rows, []string{s.Name, orDash(s.Version), orDash(s.Status), s.Description})
			}
			printRows(out, []string{"NAME", "VERSION", "STATUS", "DESCRIPTION"}, rows)
			if next != "" {
				fmt.Fprintf(out, "\nMore: --cursor %s\n", textsafe.Clean(next))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the results as JSON")
	cmd.Flags().StringVar(&source, "source", "", "A registry source id: the official one or a private one")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue from a previous page")
	return cmd
}

func registryName(arg string) (name, version string, err error) {
	name, version, _ = strings.Cut(arg, "@")
	if name == "" || strings.ContainsAny(name, "?#% \t\n") || strings.Contains(name, "..") {
		return "", "", fmt.Errorf("%q is not a registry server name", textsafe.Clean(arg))
	}
	return name, version, nil
}

func regShowCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "show <name>",
		Short: "Show the versions of a registry server and how it runs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, _, err := registryName(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			entries, _, raw, err := registryEntries(cmd, c, f.jsonOut, name, "", "")
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			found := false
			for _, v := range entries {
				if v.Name != name {
					continue
				}
				found = true
				fmt.Fprintf(out, "%s %s (%s)\n", textsafe.Clean(name), textsafe.Clean(v.Version), orDash(textsafe.Clean(v.Status)))
				for _, p := range v.Packages {
					fmt.Fprintf(out, "  package  %s %s\n", textsafe.Clean(p.RegistryType), textsafe.Strict(p.Identifier))
				}
				if v.Remotes > 0 {
					fmt.Fprintf(out, "  remote   %d (%d installable here)\n", v.Remotes, v.InstallableRemote)
				}
			}
			if !found {
				return fmt.Errorf("the registry has no server named %s", textsafe.Clean(name))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the versions as JSON")
	return cmd
}

func pathEscapeKeepSlash(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

var packageToken = regexp.MustCompile(`^[A-Za-z0-9@._/+:=~^-]+$`)

// wrapCommand turns a registry package into the command that starts it, or
// says why it cannot be done safely. Names and versions come from a registry
// anyone can publish to, so they are checked before they are put on a command line.
func wrapCommand(registryType, identifier, version string) ([]string, error) {
	if !packageToken.MatchString(identifier) || (version != "" && !packageToken.MatchString(version)) {
		return nil, fmt.Errorf("the package name %q has characters a command line should not carry", textsafe.Clean(identifier))
	}
	switch registryType {
	case "npm":
		ref := identifier
		if version != "" {
			ref += "@" + version
		}
		return []string{"npx", "-y", ref}, nil
	case "pypi":
		ref := identifier
		if version != "" {
			ref += "==" + version
		}
		return []string{"uvx", ref}, nil
	case "oci":
		ref := identifier
		if version != "" {
			ref += ":" + version
		}
		return []string{"docker", "run", "-i", "--rm", ref}, nil
	}
	return nil, fmt.Errorf("zuano does not know how to start a %q package", textsafe.Clean(registryType))
}

func regInstallCmd() *cobra.Command {
	var f approvalFlags
	var remote, pkg, wrap bool
	var source string
	cmd := &cobra.Command{
		Use:   "install <name>[@version]",
		Short: "Install a registry server on the gateway, or print how to run it behind the firewall here",
		Long: `Installs the server as an upstream of the gateway, hidden until its tools are
pinned and approved. --remote and --package choose how it runs on the gateway.

--wrap installs nothing on the gateway. It prints the command that runs the
server on this machine behind the firewall:

  zuano mcp wrap --upstream NAME -- npx -y PACKAGE@VERSION

and the 'zuano mcp install ... --firewall' that registers it in your agents.

Refused in an agent session (exit 10, agent_not_allowed).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentChange(brand.Cmd("catalog registry install")); err != nil {
				return err
			}
			name, version, err := registryName(args[0])
			if err != nil {
				return err
			}
			if remote && pkg {
				return errors.New("--remote and --package exclude each other")
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			if wrap {
				return printWrap(cmd, c, f, name, version)
			}
			entries, _, _, err := registryEntries(cmd, c, false, name, source, "")
			if err != nil {
				return err
			}
			var chosen *registryServer
			for i := range entries {
				e := &entries[i]
				if e.Name == name && (version == "" || e.Version == version) {
					if chosen != nil && source == "" && chosen.SourceID != e.SourceID {
						return fmt.Errorf("%s is listed by more than one registry source: name one with --source", textsafe.Clean(name))
					}
					if chosen == nil {
						chosen = e
					}
				}
			}
			if chosen == nil {
				return fmt.Errorf("the registry has no server %s%s", textsafe.Clean(name), versionSuffix(version))
			}
			via := "package"
			switch {
			case remote:
				via = "remote"
			case pkg:
			case chosen.InstallableRemote > 0:
				via = "remote"
			}
			body := map[string]any{"source_id": chosen.SourceID, "name": name, "version": chosen.Version, "via": via}
			var doc struct {
				Kind       string `json:"kind"`
				Version    string `json:"version"`
				UpstreamID string `json:"upstream_id"`
				Slug       string `json:"slug"`
				Reason     string `json:"reason"`
				Wrap       struct {
					Command string   `json:"command"`
					Args    []string `json:"args"`
					Note    string   `json:"note"`
				} `json:"wrap"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodPost, catalogAPI+"/registry/install", body, &doc)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			out := cmd.OutOrStdout()
			if doc.Kind == "wrap" {
				fmt.Fprintf(out, "%s cannot run on the gateway: %s\nRun it here behind the firewall:\n  %s mcp wrap --upstream %s -- %s %s\n", textsafe.Clean(name), textsafe.Clean(doc.Reason), brand.Name, registryUpstreamSlug(name), textsafe.Clean(doc.Wrap.Command), textsafe.Clean(strings.Join(doc.Wrap.Args, " ")))
				if doc.Wrap.Note != "" {
					fmt.Fprintln(out, textsafe.Strict(doc.Wrap.Note))
				}
				return nil
			}
			fmt.Fprintf(out, "Installed %s %s as %s (%s). Its tools stay hidden until they are approved in the browser.\n", textsafe.Clean(name), textsafe.Clean(doc.Version), textsafe.Clean(doc.Slug), orDash(textsafe.Clean(doc.Kind)))
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().BoolVar(&remote, "remote", false, "Run it as a remote server on the gateway")
	cmd.Flags().BoolVar(&pkg, "package", false, "Run its package on the gateway")
	cmd.Flags().StringVar(&source, "source", "", "The registry source id, when more than one lists the server")
	cmd.Flags().BoolVar(&wrap, "wrap", false, "Print how to run it behind the firewall on this machine; install nothing on the gateway")
	return cmd
}

func versionSuffix(version string) string {
	if version == "" {
		return ""
	}
	return " at version " + textsafe.Clean(version)
}

// registryUpstreamSlug names the firewall upstream a registry server gets here.
func registryUpstreamSlug(name string) string {
	upstream := strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(name[strings.LastIndex(name, "/")+1:]), "-"), "-")
	if upstream == "" {
		upstream = "registry-server"
	}
	return upstream
}

func printWrap(cmd *cobra.Command, c *client.Client, f approvalFlags, name, version string) error {
	entries, _, raw, err := registryEntries(cmd, c, f.jsonOut, name, "", "")
	if err != nil {
		return err
	}
	var chosen *registryServer
	for i := range entries {
		if entries[i].Name == name && (version == "" || entries[i].Version == version) {
			chosen = &entries[i]
			break
		}
	}
	if chosen == nil {
		return fmt.Errorf("the registry has no server %s%s", textsafe.Clean(name), versionSuffix(version))
	}
	out := cmd.OutOrStdout()
	if f.jsonOut {
		printRaw(out, raw)
		return nil
	}
	upstream := registryUpstreamSlug(name)
	for _, p := range chosen.Packages {
		argv, err := wrapCommand(p.RegistryType, p.Identifier, chosen.Version)
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "skipped a package: %v\n", err)
			continue
		}
		fmt.Fprintf(out, "Run it here behind the firewall:\n  %s mcp wrap --upstream %s -- %s\n", brand.Name, upstream, strings.Join(argv, " "))
		install := fmt.Sprintf("%s mcp install %s --command %s", brand.Name, upstream, argv[0])
		for _, a := range argv[1:] {
			install += " --arg " + a
		}
		fmt.Fprintf(out, "Register it in your agents with the firewall on:\n  %s --firewall\n", install)
		return nil
	}
	if chosen.Remotes > 0 {
		return fmt.Errorf("%s %s is a remote server, so there is nothing to run here: install it on the gateway with `%s`", textsafe.Clean(name), textsafe.Clean(chosen.Version), brand.Cmd("catalog registry install "+name+" --remote"))
	}
	return fmt.Errorf("%s %s has no package this machine can start", textsafe.Clean(name), textsafe.Clean(chosen.Version))
}

var nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)
