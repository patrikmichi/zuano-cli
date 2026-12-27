package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// catalogEntry is one item of GET /api/catalog: the resource and its latest
// published version, which a skill that was never published does not have.
type catalogEntry struct {
	Resource struct {
		ID    string `json:"id"`
		Slug  string `json:"slug"`
		Name  string `json:"name"`
		Scope string `json:"scope"`
	} `json:"resource"`
	CurrentVersion *struct {
		Semver string `json:"semver"`
	} `json:"currentVersion"`
}

// listPersonalSkills prints the skills only the caller can see.
func listPersonalSkills(cmd *cobra.Command, f approvalFlags) error {
	c, err := approvalsClient(f.gatewayURL)
	if err != nil {
		return err
	}
	var doc struct {
		Resources []catalogEntry `json:"resources"`
	}
	raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/catalog?type=skill", nil, &doc)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if f.jsonOut {
		printRaw(out, raw)
		return nil
	}
	var mine []catalogEntry
	for _, e := range doc.Resources {
		if e.Resource.Scope == "personal" {
			mine = append(mine, e)
		}
	}
	if len(mine) == 0 {
		fmt.Fprintf(out, "No personal skills. Add one with `%s`.\n", brand.Cmd("skill publish <dir> --scope personal"))
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tVERSION")
	for _, e := range mine {
		version := "draft"
		if e.CurrentVersion != nil && e.CurrentVersion.Semver != "" {
			version = e.CurrentVersion.Semver
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", textsafe.Clean(e.Resource.ID), textsafe.Clean(e.Resource.Name), textsafe.Clean(version))
	}
	_ = tw.Flush()
	fmt.Fprintf(out, "\n`%s` installs them on this machine.\n", brand.Cmd("sync"))
	return nil
}

// SkillPromoteCmd returns `zuano skill promote`.
func SkillPromoteCmd() *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   "promote <skill-id>",
		Short: "Submit a personal skill to your organisation",
		Long: `Sends a copy of a personal skill through the organisation's publish pipeline: the
same checks, and an administrator's review where the organisation requires it.
The personal skill stays until the organisation's version is approved; then you
choose whether to keep it. A plan without private publishing refuses (exit 30).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if id == "" || strings.ContainsAny(id, "/?#% ") {
				return fmt.Errorf("%q is not a skill id", textsafe.Clean(id))
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				Promotion struct {
					VersionID  string `json:"versionId"`
					FinalState string `json:"finalState"`
				} `json:"promotion"`
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/marketplace/skills/"+url.PathEscape(id)+"/promote", map[string]any{}, &res)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			fmt.Fprintf(out, "Submitted %s to your organisation (%s).\n", textsafe.Clean(id), orDash(res.Promotion.FinalState))
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	return cmd
}
