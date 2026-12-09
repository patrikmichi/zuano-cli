package cli

import (
	"fmt"
	"net/url"

	"github.com/spf13/cobra"
)

// auditFilter is the set of filters the audit routes share.
type auditFilter struct {
	from, to                     string
	user, service, tool, outcome string
}

func (f *auditFilter) bind(cmd *cobra.Command, withSearch bool) {
	cmd.Flags().StringVar(&f.from, "from", "", "First day, as YYYY-MM-DD")
	cmd.Flags().StringVar(&f.to, "to", "", "Last day, as YYYY-MM-DD")
	if withSearch {
		cmd.Flags().StringVar(&f.user, "user", "", "Only this user (email)")
		cmd.Flags().StringVar(&f.service, "service", "", "Only this service")
		cmd.Flags().StringVar(&f.tool, "tool", "", "Only this tool")
		cmd.Flags().StringVar(&f.outcome, "outcome", "", "Only this outcome")
	}
}

func (f auditFilter) query(extra url.Values) (url.Values, error) {
	q := url.Values{}
	for _, day := range []struct{ name, value string }{{"from", f.from}, {"to", f.to}} {
		if day.value == "" {
			continue
		}
		if !usageDay.MatchString(day.value) {
			return nil, fmt.Errorf("invalid --%s %q: use a date such as 2026-10-16", day.name, day.value)
		}
		q.Set(day.name, day.value)
	}
	for k, v := range map[string]string{"user": f.user, "service": f.service, "tool": f.tool, "outcome": f.outcome} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for k, vs := range extra {
		q[k] = vs
	}
	return q, nil
}

// AuditCmd returns `zuano audit`, the client for the gateway's tamper-evident
// audit log. It needs an organisation admin.
func AuditCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Export the organisation's audit log (admins)",
		Long: `'export' downloads the audit events, filtered, as JSON lines or CSV, and an
export to a file that stopped part way continues with --resume. To check an
export's signatures and hash chain, use 'compliance verify'.`,
	}
	cmd.AddCommand(auditExportCmd())
	return cmd
}
