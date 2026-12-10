package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

var (
	dayPattern   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	packPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,40}$`)
	exportWait   = 30 * time.Minute
	exportPoll   = 3 * time.Second
	downloadHTTP = func() *http.Client {
		return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("refusing to follow a redirect") }}
	}
)

// ComplianceCmd returns `zuano compliance`, the client for compliance packs.
func ComplianceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "compliance",
		Short: "Export evidence for SOC 2, ISO 27001, GDPR and other frameworks, and verify it",
		Long: `A compliance pack maps a framework's controls to evidence the gateway already
holds: audit records, access, policies, connections, registers you keep for
incidents, data subject requests and access reviews. An export is a signed
bundle for a date range (the end day is not included) that an auditor can check
without trusting the gateway: 'verify' recomputes the audit hash chain and
checks the signatures offline.

A pack shows what the gateway can evidence and where a person must supply it. It
is not legal advice and does not certify compliance.

Changes (exports, schedules, shares, registers, deleting) are for a person:
refused while ZUANO_AGENT is set (exit 10). Auditors can use the read commands.

export --wait exit status
  0   the bundle is ready (and downloaded with --out)
  17  still running when --wait-timeout ended
  20  the export failed
  30-33  the plan does not allow it

verify exit status
  0   the bundle is valid
  45  verification failed; each file or event that does not check out is named
  46  the public keys could not be obtained`,
	}
	cmd.AddCommand(compliancePacksCmd(), complianceControlsCmd(), complianceExportCmd(), complianceExportsCmd(), complianceSchedulesCmd(),
		complianceShareCmd(), complianceVerifyCmd(), complianceIncidentsCmd(), complianceDSRCmd(), complianceAccessReviewCmd())
	return cmd
}

func checkDay(name, v string) error {
	if v == "" || dayPattern.MatchString(v) {
		return nil
	}
	return fmt.Errorf("invalid --%s %q: use YYYY-MM-DD", name, textsafe.Clean(v))
}

func rangeQuery(from, to string) func(*cobra.Command) func() string {
	return func(cmd *cobra.Command) func() string {
		cmd.Flags().StringVar(&from, "from", "", "First day, YYYY-MM-DD")
		cmd.Flags().StringVar(&to, "to", "", "Day to stop before, YYYY-MM-DD")
		return func() string {
			q := url.Values{}
			if from != "" {
				q.Set("from", from)
			}
			if to != "" {
				q.Set("to", to)
			}
			if len(q) == 0 {
				return ""
			}
			return "?" + q.Encode()
		}
	}
}

func compliancePacksCmd() *cobra.Command {
	var from, to string
	return listCommand("packs", "List the compliance packs and how much of each the gateway can evidence",
		"/api/compliance/packs", "packs", "No compliance packs.",
		[]column{{"PACK", "id"}, {"NAME", "name"}, {"VERSION", "version"}, {"COVERED", "coverage.covered"}, {"PARTIAL", "coverage.partial"}, {"GAPS", "coverage.gaps"}, {"TOTAL", "coverage.total"}},
		rangeQuery(from, to))
}

func complianceControlsCmd() *cobra.Command {
	var f approvalFlags
	var pack, from, to string
	var gapsOnly bool
	cmd := &cobra.Command{
		Use:   "controls --pack soc2 [--from D --to D] [--gaps]",
		Short: "List a pack's controls with their status and the evidence behind each",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !packPattern.MatchString(pack) {
				return errors.New("--pack is required, such as soc2")
			}
			if err := errors.Join(checkDay("from", from), checkDay("to", to)); err != nil {
				return err
			}
			q := url.Values{}
			if from != "" {
				q.Set("from", from)
			}
			if to != "" {
				q.Set("to", to)
			}
			path := "/api/compliance/packs/" + url.PathEscape(pack) + "/controls"
			if len(q) > 0 {
				path += "?" + q.Encode()
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Controls []map[string]any `json:"controls"`
			}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, path, nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			rows := doc.Controls[:0]
			for _, r := range doc.Controls {
				if !gapsOnly || fieldText(r, "status") == "gap" || fieldText(r, "status") == "partial" || fieldText(r, "status") == "manual" {
					rows = append(rows, r)
				}
			}
			if len(rows) == 0 {
				fmt.Fprintln(out, "No controls to show.")
				return nil
			}
			printTable(out, rows, []column{{"CONTROL", "id"}, {"TITLE", "title"}, {"STATUS", "status"}, {"SOURCES", "sources"}, {"RECORDS", "records"}, {"NOTE", "gapNote"}})
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	fl := cmd.Flags()
	fl.StringVar(&pack, "pack", "", "The pack, such as soc2")
	fl.StringVar(&from, "from", "", "First day, YYYY-MM-DD")
	fl.StringVar(&to, "to", "", "Day to stop before, YYYY-MM-DD")
	fl.BoolVar(&gapsOnly, "gaps", false, "Only controls that are not fully covered")
	return cmd
}

func complianceExportCmd() *cobra.Command {
	var f approvalFlags
	var pack, from, to, outFile string
	var wait bool
	var waitTimeout time.Duration
	cmd := &cobra.Command{
		Use:   "export --pack soc2 --from D --to D [--wait] [--out bundle.zip]",
		Short: "Create a signed evidence bundle for a date range",
		Long: `Starts the export as a background job. With --wait, follows it and, with --out,
downloads the bundle when it is ready. The range includes --from and stops before
--to. Check the bundle with 'zuano compliance verify'.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance export")); err != nil {
				return err
			}
			if !packPattern.MatchString(pack) || !dayPattern.MatchString(from) || !dayPattern.MatchString(to) {
				return errors.New("--pack, --from and --to (YYYY-MM-DD) are required")
			}
			if from >= to {
				return errors.New("--from must be before --to")
			}
			if outFile != "" && !wait {
				return errors.New("--out needs --wait, since the bundle is not ready until the job finishes")
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var started struct {
				ExportID string `json:"export_id"`
				JobID    string `json:"job_id"`
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/compliance/exports", map[string]any{"pack": pack, "from": from, "to": to}, &started)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if started.ExportID == "" || started.JobID == "" {
				return errors.New("the gateway did not say which export started")
			}
			if !wait {
				if f.jsonOut {
					printRaw(out, raw)
					return nil
				}
				fmt.Fprintf(out, "Export %s started (%s). Follow it with `%s`.\n", textsafe.Clean(started.ExportID), textsafe.Clean(started.JobID), brand.Cmd("compliance exports show "+started.ExportID))
				return nil
			}
			if err := waitExportJob(cmd, c, started.JobID, waitTimeout); err != nil {
				return err
			}
			if !f.jsonOut {
				fmt.Fprintf(out, "Export %s is ready.\n", textsafe.Clean(started.ExportID))
			}
			if outFile == "" {
				return nil
			}
			paths, err := downloadExport(cmd, c, started.ExportID, outFile)
			if err != nil {
				return err
			}
			if !f.jsonOut {
				if len(paths) == 1 {
					fmt.Fprintf(out, "Wrote %s. Check it with `%s`.\n", textsafe.Clean(paths[0]), brand.Cmd("compliance verify "+paths[0]))
				} else {
					fmt.Fprintf(out, "Wrote %d volumes. Check them together with `%s`.\n", len(paths), brand.Cmd("compliance verify "+strings.Join(paths, " ")))
				}
			}
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	fl := cmd.Flags()
	fl.StringVar(&pack, "pack", "", "The pack, such as soc2")
	fl.StringVar(&from, "from", "", "First day, YYYY-MM-DD")
	fl.StringVar(&to, "to", "", "Day to stop before, YYYY-MM-DD")
	fl.BoolVar(&wait, "wait", false, "Follow the job until the bundle is ready")
	fl.DurationVar(&waitTimeout, "wait-timeout", exportWait, "How long --wait follows the job")
	fl.StringVar(&outFile, "out", "", "With --wait: download the bundle to this file")
	return cmd
}

// waitExportJob follows a job to its end: exit 17 when time runs out, 20 when
// the export fails.
func waitExportJob(cmd *cobra.Command, c *client.Client, jobID string, total time.Duration) error {
	deadline := time.Now().Add(total)
	for {
		raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, jobPath(jobID), nil, nil)
		if err != nil {
			return err
		}
		doc, err := jobStatusOf(raw)
		if err != nil {
			return err
		}
		switch doc.Status {
		case "succeeded":
			return nil
		case "failed", "dead", "cancelled":
			msg := "the export " + doc.Status
			if e := doc.errorText(); e != "" {
				msg += ": " + textsafe.Clean(e)
			}
			return &ExitError{Code: exitRunFailed, Msg: msg}
		}
		if time.Now().After(deadline) {
			return &ExitError{Code: exitWaitTimeout, Msg: fmt.Sprintf("the export is still running after %s; follow it with `%s`", total, brand.Cmd("compliance exports list"))}
		}
		select {
		case <-cmd.Context().Done():
			return cmd.Context().Err()
		case <-time.After(exportPoll):
		}
	}
}

// downloadExport fetches every volume of a ready bundle from its short-lived
// signed addresses and returns where each was written. The addresses get no
// credentials and must be https, or on the gateway itself. The gateway gives no
// hash for a volume: the bundle is checked by `compliance verify`, whose signed
// manifest lists every file.
func downloadExport(cmd *cobra.Command, c *client.Client, id, outFile string) ([]string, error) {
	var dl struct {
		Links []struct {
			Volume   int    `json:"volume"`
			URL      string `json:"url"`
			Filename string `json:"filename"`
		} `json:"links"`
	}
	if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/compliance/exports/"+url.PathEscape(id)+"/download", nil, &dl); err != nil {
		return nil, err
	}
	if len(dl.Links) == 0 {
		return nil, errors.New("the gateway gave no download address for the export")
	}
	sort.Slice(dl.Links, func(i, j int) bool { return dl.Links[i].Volume < dl.Links[j].Volume })
	base, berr := url.Parse(c.GatewayURL)
	names := map[string]bool{}
	dests := make([]string, len(dl.Links))
	asDir := outFile == "" || strings.HasSuffix(outFile, string(filepath.Separator))
	if info, err := os.Stat(outFile); err == nil && info.IsDir() {
		asDir = true
	}
	if !asDir && len(dl.Links) > 1 {
		return nil, fmt.Errorf("the bundle has %d volumes; give --out a directory (ending in %q)", len(dl.Links), string(filepath.Separator))
	}
	for i, l := range dl.Links {
		u, err := url.Parse(l.URL)
		if l.Volume != i+1 {
			return nil, errors.New("the gateway's download addresses do not number the volumes from 1 without a gap")
		}
		if err != nil || berr != nil || (u.Scheme != "https" && (u.Scheme != base.Scheme || u.Host != base.Host)) {
			return nil, errors.New("the gateway gave a download address that is neither https nor on the gateway; refusing to fetch it")
		}
		dests[i] = outFile
		if asDir {
			name := filepath.Base(l.Filename)
			if name == "." || name == ".." || name == string(filepath.Separator) {
				name = fmt.Sprintf("%s-%03d.zip", id, l.Volume)
			}
			if names[name] {
				return nil, errors.New("the gateway gave two volumes the same file name")
			}
			names[name] = true
			dests[i] = filepath.Join(outFile, name)
		}
	}
	var written []string
	for i, l := range dl.Links {
		if err := downloadVolume(cmd, l.URL, dests[i]); err != nil {
			for _, p := range written {
				_ = os.Remove(p)
			}
			return nil, err
		}
		written = append(written, dests[i])
	}
	return written, nil
}

// downloadVolume streams one address into a file, in place only when complete.
func downloadVolume(cmd *cobra.Command, address, dest string) error {
	req, err := http.NewRequestWithContext(cmd.Context(), http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	resp, err := downloadHTTP().Do(req)
	if err != nil {
		return fmt.Errorf("download the bundle: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download the bundle: HTTP %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".bundle-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download the bundle: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

func complianceExportsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "exports", Short: "List, show and delete exports"}
	list := listCommand("list", "List exports, newest first", "/api/compliance/exports", "exports", "No exports.",
		[]column{{"EXPORT", "id"}, {"PACK", "pack"}, {"FROM", "rangeFrom"}, {"TO", "rangeTo"}, {"STATUS", "status"}, {"EXPIRES", "expiresAt"}}, nil)
	show := showCommand("show <id>", "Show one export", "/api/compliance/exports", "export")
	cmd.AddCommand(list, show, complianceDeleteCmd("delete <id>", "Delete an export and its bundle now", "/api/compliance/exports"))
	return cmd
}

// complianceDeleteCmd builds a confirmed DELETE of path/<arg>.
func complianceDeleteCmd(use, short, path string) *cobra.Command {
	var f approvalFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance " + strings.Fields(use)[0])); err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			if err := confirmOrYes(cmd, yes, fmt.Sprintf("Delete %s?", textsafe.Clean(args[0]))); err != nil {
				return err
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodDelete, path+"/"+url.PathEscape(args[0]), nil, nil)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted %s.\n", textsafe.Clean(args[0]))
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Delete without asking")
	return cmd
}

func complianceSchedulesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "schedules", Short: "Export on a schedule"}
	list := listCommand("list", "List scheduled exports", "/api/compliance/schedules", "schedules", "No schedules.",
		[]column{{"SCHEDULE", "id"}, {"PACK", "pack"}, {"CADENCE", "cadence"}, {"SHARED WITH", "recipients"}, {"ENABLED", "enabled"}, {"NEXT RUN", "nextRunAt"}}, nil)
	var f approvalFlags
	var pack, frequency string
	var recipients []string
	create := &cobra.Command{
		Use:   "create --pack soc2 --frequency monthly --to auditor@firm.example",
		Short: "Create a scheduled export, shared with an auditor each time",
		Long:  "Each run exports the whole calendar period before it (the previous month, quarter or year) and sends it to every --to address.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance schedules create")); err != nil {
				return err
			}
			if !packPattern.MatchString(pack) {
				return errors.New("--pack is required, such as soc2")
			}
			switch frequency {
			case "monthly", "quarterly", "yearly":
			default:
				return fmt.Errorf("invalid --frequency %q: use monthly, quarterly or yearly", textsafe.Clean(frequency))
			}
			if len(recipients) == 0 {
				return errors.New("--to is required: the address of the person each export is sent to")
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				Schedule struct {
					ID string `json:"id"`
				} `json:"schedule"`
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/compliance/schedules", map[string]any{"pack": pack, "cadence": frequency, "recipients": recipients}, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created schedule %s.\n", textsafe.Clean(res.Schedule.ID))
			return nil
		},
	}
	f.bind(create, "Print the response body unchanged")
	create.Flags().StringVar(&pack, "pack", "", "The pack, such as soc2")
	create.Flags().StringVar(&frequency, "frequency", "monthly", "monthly, quarterly or yearly")
	create.Flags().StringArrayVar(&recipients, "to", nil, "An auditor to send each export to, by email; repeatable (1 to 20)")
	cmd.AddCommand(list, create, complianceDeleteCmd("delete <id>", "Delete a schedule", "/api/compliance/schedules"))
	return cmd
}

func complianceShareCmd() *cobra.Command {
	var f approvalFlags
	var to, expires string
	cmd := &cobra.Command{
		Use:   "share <export-id> --to auditor@firm.example [--expires 14d]",
		Short: "Give an auditor a link to download an export",
		Long: `The link needs the auditor to receive a code at the email address you name, and
stops working after --expires. Anyone holding the link and the code can download
the bundle, so send it only to that person.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance share")); err != nil {
				return err
			}
			if !strings.Contains(to, "@") {
				return errors.New("--to must be an email address")
			}
			d, err := parseDays(expires)
			if err != nil || d < 24*time.Hour || d > 30*24*time.Hour {
				return fmt.Errorf("invalid --expires %q: use 1d to 30d", textsafe.Clean(expires))
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				Share struct {
					ExpiresAt string `json:"expiresAt"`
				} `json:"share"`
				Token string `json:"token"`
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/compliance/exports/"+url.PathEscape(args[0])+"/shares", map[string]any{"recipientEmail": to, "days": int(d.Hours() / 24)}, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			if res.Token == "" {
				return errors.New("the gateway did not return the link's token")
			}
			link := strings.TrimRight(c.GatewayURL, "/") + "/share/compliance/" + url.PathEscape(res.Token)
			fmt.Fprintf(cmd.OutOrStdout(), "Share link for %s, valid until %s:\n  %s\nThe gateway also emails the link to that address.\n", textsafe.Clean(to), textsafe.Clean(res.Share.ExpiresAt), textsafe.Clean(link))
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().StringVar(&to, "to", "", "The auditor's email address")
	cmd.Flags().StringVar(&expires, "expires", "14d", "How long the link works, 1d to 90d")
	return cmd
}

func complianceIncidentsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "incidents", Short: "The incident register"}
	list := listCommand("list", "List incidents", "/api/compliance/incidents", "incidents", "No incidents.",
		[]column{{"INCIDENT", "id"}, {"TITLE", "title"}, {"SEVERITY", "severity"}, {"STATUS", "status"}, {"DETECTED", "detectedAt"}}, nil)
	show := showCommand("show <id>", "Show one incident", "/api/compliance/incidents", "incident")
	var f approvalFlags
	var title, severity, detectedAt, description string
	create := &cobra.Command{
		Use:   "create --title T --severity high [--detected-at TIME] [--description TEXT|-]",
		Short: "Record an incident",
		Long:  `--description - reads the description from standard input. It is stored sealed.`,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance incidents create")); err != nil {
				return err
			}
			switch severity {
			case "low", "medium", "high", "critical":
			default:
				return fmt.Errorf("invalid --severity %q: use low, medium, high or critical", textsafe.Clean(severity))
			}
			if strings.TrimSpace(title) == "" {
				return errors.New("--title is required")
			}
			if detectedAt == "" {
				detectedAt = time.Now().UTC().Format(time.RFC3339)
			} else if _, err := time.Parse(time.RFC3339, detectedAt); err != nil {
				return fmt.Errorf("invalid --detected-at %q: use RFC 3339, such as 2026-10-15T09:30:00Z", textsafe.Clean(detectedAt))
			}
			if description == "-" {
				data, err := readInput(cmd)
				if err != nil {
					return err
				}
				description = string(data)
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				Incident struct {
					ID string `json:"id"`
				} `json:"incident"`
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/compliance/incidents", map[string]any{"title": title, "severity": severity, "detectedAt": detectedAt, "description": description}, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Recorded incident %s.\n", textsafe.Clean(res.Incident.ID))
			return nil
		},
	}
	f.bind(create, "Print the response body unchanged")
	create.Flags().StringVar(&title, "title", "", "A short title")
	create.Flags().StringVar(&severity, "severity", "medium", "low, medium, high or critical")
	create.Flags().StringVar(&detectedAt, "detected-at", "", "When it was detected, RFC 3339 (default now)")
	create.Flags().StringVar(&description, "description", "", "What happened, or - for standard input")
	cmd.AddCommand(list, show, create)
	return cmd
}

func complianceDSRCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "dsr", Short: "The register of data subject requests"}
	list := listCommand("list", "List requests", "/api/compliance/dsr", "requests", "No requests.",
		[]column{{"REQUEST", "id"}, {"TYPE", "type"}, {"STATUS", "status"}, {"RECEIVED", "receivedAt"}, {"DUE", "dueAt"}, {"OVERDUE", "overdue"}}, nil)
	var f approvalFlags
	var kind, subject string
	create := &cobra.Command{
		Use:   "create --kind access|erasure|rectification|restriction|portability|objection --subject EMAIL",
		Short: "Record a data subject request",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance dsr create")); err != nil {
				return err
			}
			switch kind {
			case "access", "erasure", "rectification", "restriction", "portability", "objection":
			default:
				return fmt.Errorf("invalid --kind %q: use access, erasure, rectification, restriction, portability or objection", textsafe.Clean(kind))
			}
			if !strings.Contains(subject, "@") {
				return errors.New("--subject must be the person's email address")
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				Request struct {
					ID string `json:"id"`
				} `json:"request"`
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/compliance/dsr", map[string]any{"type": kind, "subjectEmail": subject}, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Recorded request %s.\n", textsafe.Clean(res.Request.ID))
			return nil
		},
	}
	f.bind(create, "Print the response body unchanged")
	create.Flags().StringVar(&kind, "kind", "", "access, erasure, rectification, restriction, portability or objection")
	create.Flags().StringVar(&subject, "subject", "", "The person's email address")
	cmd.AddCommand(list, create, complianceDSRStepCmd())
	return cmd
}

// dsrActions are the steps the gateway takes a data subject request through.
var dsrActions = []string{"verify", "erase", "sync", "extend", "complete", "reject"}

func complianceDSRStepCmd() *cobra.Command {
	var f approvalFlags
	var action, outcome, reason string
	var yes bool
	cmd := &cobra.Command{
		Use:   "execute <id> --action verify|erase|sync|extend|complete|reject",
		Short: "Move a request one step: verify the person, erase their data, check progress, extend, complete or reject it",
		Long: `verify confirms the person's identity, erase starts the erasure (needs a
passkey confirmation and cannot be undone), sync re-reads its progress, extend
uses the extra time the law allows, and complete (--outcome) or reject
(--reason) closes the request.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance dsr execute")); err != nil {
				return err
			}
			if !slices.Contains(dsrActions, action) {
				return fmt.Errorf("--action is required: use %s", strings.Join(dsrActions, ", "))
			}
			body := map[string]any{"action": action}
			switch action {
			case "complete":
				if strings.TrimSpace(outcome) == "" {
					return errors.New("complete needs --outcome, what was done")
				}
				body["outcome"] = outcome
			case "reject":
				if strings.TrimSpace(reason) == "" {
					return errors.New("reject needs --reason")
				}
				body["reason"] = reason
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			if action == "erase" {
				if err := confirmOrYes(cmd, yes, fmt.Sprintf("Erase the data for request %s? It cannot be undone.", textsafe.Clean(args[0]))); err != nil {
					return err
				}
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/compliance/dsr/"+url.PathEscape(args[0])+"/execute", body, nil)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s done.\n", textsafe.Clean(args[0]), action)
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().StringVar(&action, "action", "", "verify, erase, sync, extend, complete or reject")
	cmd.Flags().StringVar(&outcome, "outcome", "", "With complete: what was done")
	cmd.Flags().StringVar(&reason, "reason", "", "With reject: why")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Erase without asking")
	return cmd
}

// complianceActionCmd builds a confirmed POST of path/<arg>/<action>.
func complianceActionCmd(use, short, path, action, warning string) *cobra.Command {
	var f approvalFlags
	var yes bool
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance " + strings.Fields(use)[0])); err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			if err := confirmOrYes(cmd, yes, fmt.Sprintf("%s %s? %s", strings.Fields(use)[0], textsafe.Clean(args[0]), warning)); err != nil {
				return err
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, path+"/"+url.PathEscape(args[0])+"/"+action, map[string]any{}, nil)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s done.\n", textsafe.Clean(args[0]), action)
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Do it without asking")
	return cmd
}

func complianceAccessReviewCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "access-review", Short: "Run an access review campaign for evidence"}
	var f approvalFlags
	var scope, title string
	var dueDays int
	start := &cobra.Command{
		Use:   "start [--scope all|admins|agents|group:<id>] [--due-days 14]",
		Short: "Start a campaign: each reviewer keeps, revokes or changes the access they own",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := refuseAgentChange(brand.Cmd("compliance access-review start")); err != nil {
				return err
			}
			if scope != "all" && scope != "admins" && scope != "agents" && !strings.HasPrefix(scope, "group:") {
				return fmt.Errorf("invalid --scope %q: use all, admins, agents or group:<id>", textsafe.Clean(scope))
			}
			kind, group := map[string]string{"all": "all_members", "admins": "admins", "agents": "agents"}[scope], ""
			if kind == "" {
				kind, group = "group", strings.TrimPrefix(scope, "group:")
			}
			scopeBody := map[string]any{"kind": kind}
			if group != "" {
				scopeBody["group"] = group
			}
			if title == "" {
				title = "Access review " + time.Now().UTC().Format("2006-01-02")
			}
			if dueDays < 1 {
				return errors.New("--due-days must be at least 1")
			}
			dueAt := time.Now().UTC().AddDate(0, 0, dueDays).Format("2006-01-02")
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				Review struct {
					ID string `json:"id"`
				} `json:"review"`
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/compliance/access-reviews", map[string]any{"title": title, "scope": scopeBody, "dueAt": dueAt}, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Started review %s. Follow it with `%s`.\n", textsafe.Clean(res.Review.ID), brand.Cmd("compliance access-review status "+res.Review.ID))
			return nil
		},
	}
	f.bind(start, "Print the response body unchanged")
	start.Flags().StringVar(&scope, "scope", "all", "Who is reviewed: all, admins, agents or group:<id>")
	start.Flags().IntVar(&dueDays, "due-days", 14, "Days reviewers have")
	start.Flags().StringVar(&title, "title", "", "The campaign's name (default: Access review and today's date)")
	status := showCommand("status <id>", "Show a campaign's progress", "/api/compliance/access-reviews", "review")
	apply := complianceActionCmd("apply <id>", "Carry out the revocations the reviewers decided (needs a passkey confirmation)", "/api/compliance/access-reviews", "apply", "Roles, grants and keys the reviewers revoked are removed now.")
	cmd.AddCommand(start, status, apply)
	return cmd
}
