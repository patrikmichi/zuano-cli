package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/policyfile"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

const maxDLPInput = 4 << 20

// DLPCmd returns `zuano dlp`, the client for data loss prevention.
func DLPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dlp",
		Short: "See and change what the gateway does with sensitive data in tool calls",
		Long: `Data loss prevention finds secrets and personal data in what goes to and comes
back from tools, and blocks, masks, tokenizes or holds it for approval by rule.
These commands read and replace the policy, test a sample, list findings and
mark false positives. A finding never holds the value, only its class and a
count; 'test' prints masked previews.

Changing the policy is for a person: 'policy apply' is refused while ZUANO_AGENT
is set (exit 10), and a loosening change needs a passkey confirmation. A call
that DLP blocks ends with exit 10, one it holds for approval with exit 12.`,
	}
	cmd.AddCommand(dlpPolicyCmd(), dlpTestCmd(), dlpFindingsCmd(), dlpStatsCmd(), dlpFeedbackCmd(), dlpHashCmd())
	return cmd
}

// readInput reads what was piped in. A terminal is refused: the value would
// be typed into shell history or left on screen.
func readInput(cmd *cobra.Command) ([]byte, error) {
	in := cmd.InOrStdin()
	if f, ok := in.(*os.File); ok && isInteractiveTerminal(f) {
		return nil, errors.New("this reads standard input; pipe or redirect a file into it")
	}
	data, err := io.ReadAll(io.LimitReader(in, maxDLPInput+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDLPInput {
		return nil, fmt.Errorf("the input is larger than %d bytes", maxDLPInput)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errors.New("the input is empty")
	}
	return data, nil
}

// parseSince turns 24h or 7d into a start time.
func parseSince(s string) (time.Time, error) {
	d, err := parseDays(s)
	if err != nil || d <= 0 {
		return time.Time{}, fmt.Errorf("invalid --since %q: use a duration such as 24h or 7d", textsafe.Clean(s))
	}
	return time.Now().UTC().Add(-d), nil
}

func parseDays(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil {
			return 0, err
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

func dlpPolicyCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "policy", Short: "Read, check and replace the DLP policy"}
	cmd.AddCommand(dlpPolicyGetCmd(), dlpPolicyApplyCmd(), dlpPolicyVersionsCmd())
	return cmd
}

func dlpPolicyGetCmd() *cobra.Command {
	var f approvalFlags
	var asYAML bool
	cmd := &cobra.Command{
		Use:   "get [--yaml]",
		Short: "Show the active DLP policy",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Policy  json.RawMessage `json:"policy"`
				Version *int            `json:"version"`
				Source  *string         `json:"source"`
			}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/admin/dlp/policy", nil, &doc)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			var spec struct {
				Mode  string            `json:"mode"`
				Rules []json.RawMessage `json:"rules"`
			}
			_ = json.Unmarshal(doc.Policy, &spec)
			if asYAML {
				var generic any
				if err := json.Unmarshal(doc.Policy, &generic); err != nil {
					return err
				}
				text, err := yaml.Marshal(generic)
				if err != nil {
					return err
				}
				_, err = cmd.OutOrStdout().Write(text)
				return err
			}
			version := "unsaved"
			if doc.Version != nil {
				version = strconv.Itoa(*doc.Version)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "DLP policy version %s: mode %s, %d rule(s). Print it as a file with `%s`.\n", version, orDash(textsafe.Clean(spec.Mode)), len(spec.Rules), brand.Cmd("dlp policy get --yaml"))
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().BoolVar(&asYAML, "yaml", false, "Print the policy as the YAML document you can apply")
	return cmd
}

func dlpPolicyApplyCmd() *cobra.Command {
	var f approvalFlags
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "apply <file> [--dry-run]",
		Short: "Check a DLP policy file, show its impact, and replace the active policy",
		Long: `--dry-run sends the file for checking only and prints the difference from the
active policy and what the new rules would have done to the last days of real
traffic. Without it the file becomes the active policy as a new version; in
strict mode, or when it loosens anything, that needs a passkey confirmation.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !dryRun {
				if err := refuseAgentChange(brand.Cmd("dlp policy apply")); err != nil {
					return err
				}
			}
			data, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read %s: %w", textsafe.Clean(args[0]), err)
			}
			if len(data) > policyfile.MaxDocumentBytes {
				return fmt.Errorf("%s is larger than %d bytes", textsafe.Clean(args[0]), policyfile.MaxDocumentBytes)
			}
			var document any
			if err := yaml.Unmarshal(data, &document); err != nil {
				return fmt.Errorf("%s is not a policy document: %w", textsafe.Clean(args[0]), err)
			}
			document = jsonCompatible(document)
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if dryRun {
				var active struct {
					Policy json.RawMessage `json:"policy"`
				}
				if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/admin/dlp/policy", nil, &active); err != nil {
					return err
				}
				r, err := gatewayExchange(cmd.Context(), c, http.MethodPost, "/api/admin/dlp/impact?days=7", map[string]any{"draft": document}, nil)
				if err != nil {
					return err
				}
				if !r.ok() {
					return policyFailure(cmd.ErrOrStderr(), r)
				}
				if f.jsonOut {
					printRaw(out, r.Body)
					return nil
				}
				var im struct {
					Scanned        int  `json:"scanned"`
					Cut            bool `json:"cut"`
					WouldBlock     int  `json:"wouldBlock"`
					WouldHold      int  `json:"wouldHold"`
					WouldTransform int  `json:"wouldTransform"`
					Rules          []struct {
						RuleID string `json:"ruleId"`
						Calls  int    `json:"calls"`
					} `json:"rules"`
				}
				_ = json.Unmarshal(r.Body, &im)
				printChanges(out, dlpPolicyChanges(active.Policy, document))
				fmt.Fprintf(out, "Over the last 7 days (%d call(s) replayed) the new rules would have blocked %d, held %d and masked or tokenized %d.\n", im.Scanned, im.WouldBlock, im.WouldHold, im.WouldTransform)
				for _, rule := range im.Rules {
					fmt.Fprintf(out, "  %s: %d call(s)\n", textsafe.Clean(rule.RuleID), rule.Calls)
				}
				fmt.Fprintln(out, "[dry-run] nothing was changed")
				return nil
			}
			r, err := gatewayExchange(cmd.Context(), c, http.MethodPut, "/api/admin/dlp/policy", map[string]any{"document": document}, nil)
			if err != nil {
				return err
			}
			if !r.ok() {
				return policyFailure(cmd.ErrOrStderr(), r)
			}
			if f.jsonOut {
				printRaw(out, r.Body)
				return nil
			}
			var res struct {
				Version int  `json:"version"`
				Created bool `json:"created"`
			}
			_ = json.Unmarshal(r.Body, &res)
			if !res.Created {
				fmt.Fprintf(out, "The DLP policy already is version %d: nothing changed.\n", res.Version)
				return nil
			}
			fmt.Fprintf(out, "The DLP policy is now version %d.\n", res.Version)
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Only check and show the impact; change nothing")
	return cmd
}

func dlpPolicyVersionsCmd() *cobra.Command {
	var f approvalFlags
	var cursor string
	cmd := &cobra.Command{
		Use:   "versions",
		Short: "List the DLP policy versions, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			path := "/api/admin/dlp/policy/versions"
			if cursor != "" {
				path += "?cursor=" + url.QueryEscape(cursor)
			}
			raw, rows, more, err := listAllPages(cmd.Context(), c, path, "versions")
			if err != nil {
				return err
			}
			warnCutShort(cmd, more)
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "VERSION\tAT\tBY\tSOURCE\tACTIVE")
			for _, v := range rows {
				active := ""
				if b, _ := v["active"].(bool); b {
					active = "yes"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", fieldText(v, "version"), fieldText(v, "createdAt"), orDash(fieldText(v, "createdBy")), orDash(fieldText(v, "source")), orDash(active))
			}
			return tw.Flush()
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Start after this cursor, to continue a list that stopped at the page limit")
	return cmd
}

func dlpTestCmd() *cobra.Command {
	var f approvalFlags
	var service, tool, direction string
	cmd := &cobra.Command{
		Use:   "test [--service S --tool T] [--direction in|out] < file",
		Short: "Show what DLP would find and do for a sample read from standard input",
		Long: `Sends the sample to the gateway for one check and prints the classes found
with masked previews and the decision. The gateway neither logs nor stores it.
--direction out is data going to a tool, in is a tool's result coming back.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir := map[string]string{"in": "inbound", "out": "outbound"}[direction]
			if dir == "" {
				return fmt.Errorf("invalid --direction %q: use in or out", textsafe.Clean(direction))
			}
			data, err := readInput(cmd)
			if err != nil {
				return err
			}
			body := map[string]any{"direction": dir}
			var parsed any
			if json.Unmarshal(data, &parsed) == nil {
				switch parsed.(type) {
				case map[string]any, []any:
					body["json"] = parsed
				}
			}
			if body["json"] == nil {
				body["text"] = string(data)
			}
			if service != "" {
				body["service"] = service
			}
			if tool != "" {
				body["tool"] = tool
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				Findings []struct {
					Class    string `json:"class"`
					Detector string `json:"detector"`
					Level    string `json:"level"`
					Path     string `json:"path"`
					Preview  string `json:"preview"`
					Action   string `json:"action"`
					RuleID   string `json:"ruleId"`
				} `json:"findings"`
				Truncated    bool   `json:"truncated"`
				Outcome      string `json:"outcome"`
				WouldOutcome string `json:"wouldOutcome"`
				Enforced     bool   `json:"enforced"`
				Message      string `json:"message"`
			}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodPost, "/api/admin/dlp/test", body, &res)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(res.Findings) == 0 {
				fmt.Fprintln(out, "Nothing sensitive found.")
			}
			for _, fd := range res.Findings {
				fmt.Fprintf(out, "  %-24s %-10s %-10s %s\n", textsafe.Clean(fd.Class), orDash(textsafe.Clean(fd.Level)), orDash(textsafe.Clean(fd.Action)), textsafe.Clean(fd.Preview))
			}
			if res.Truncated {
				fmt.Fprintln(out, "More findings were left out of the list.")
			}
			decision := orDash(textsafe.Clean(res.Outcome))
			if !res.Enforced && res.WouldOutcome != "" && res.WouldOutcome != res.Outcome {
				decision += " (monitor mode: " + textsafe.Clean(res.WouldOutcome) + " once enforced)"
			}
			fmt.Fprintf(out, "Decision: %s\n", decision)
			if res.Message != "" {
				fmt.Fprintln(out, textsafe.Clean(res.Message))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	fl := cmd.Flags()
	fl.StringVar(&service, "service", "", "The tool's service")
	fl.StringVar(&tool, "tool", "", "The tool")
	fl.StringVar(&direction, "direction", "out", "out (to the tool) or in (from the tool)")
	return cmd
}

func dlpFindingsCmd() *cobra.Command {
	var f approvalFlags
	var since, class, service, cursor string
	cmd := &cobra.Command{
		Use:   "findings [--since 24h] [--class 'pii.*'] [--service S]",
		Short: "List what DLP found, newest first, without the values",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			from, err := parseSince(since)
			if err != nil {
				return err
			}
			q := url.Values{"from": {from.Format(time.RFC3339)}}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			if class != "" {
				q.Set("class", class)
			}
			if service != "" {
				q.Set("service", service)
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			doc := listPage[dlpFinding]{legacyItems: "findings"}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/admin/dlp/findings?"+q.Encode(), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				if doc.NextCursor != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "More findings follow; continue with --cursor %s\n", textsafe.Clean(doc.NextCursor))
				}
				return nil
			}
			if len(doc.Items) == 0 {
				fmt.Fprintln(out, "No findings.")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tAT\tCLASSES\tTOOL\tOUTCOME")
			for _, x := range doc.Items {
				outcome := textsafe.Clean(x.Outcome)
				if !x.Enforced {
					outcome += " (monitor)"
				}
				names := make([]string, 0, len(x.Classes))
				for name, n := range x.Classes {
					names = append(names, fmt.Sprintf("%s x%d", textsafe.Clean(name), n))
				}
				sort.Strings(names)
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s.%s\t%s\n", textsafe.Clean(x.ID), textsafe.Clean(x.TS), strings.Join(names, ", "), textsafe.Clean(x.Service), textsafe.Clean(x.Tool), outcome)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			if doc.NextCursor != "" {
				fmt.Fprintf(out, "\nMore findings: --cursor %s\n", textsafe.Clean(doc.NextCursor))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	fl := cmd.Flags()
	fl.StringVar(&since, "since", "24h", "How far back: 24h, 7d")
	fl.StringVar(&class, "class", "", "Only this class, such as pii.* or secret.credential")
	fl.StringVar(&service, "service", "", "Only this service")
	fl.StringVar(&cursor, "cursor", "", "Continue after this cursor")
	return cmd
}

type dlpFinding struct {
	ID       string         `json:"id"`
	TS       string         `json:"ts"`
	Service  string         `json:"service"`
	Tool     string         `json:"tool"`
	Outcome  string         `json:"outcome"`
	Enforced bool           `json:"enforced"`
	Classes  map[string]int `json:"classes"`
}

func dlpStatsCmd() *cobra.Command {
	var f approvalFlags
	var since, groupBy string
	cmd := &cobra.Command{
		Use:   "stats [--since 7d] [--group-by class|service|tool|agent|rule]",
		Short: "Count findings by class, service, tool, agent or rule",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch groupBy {
			case "class", "service", "tool", "agent", "rule":
			default:
				return fmt.Errorf("invalid --group-by %q: use class, service, tool, agent or rule", textsafe.Clean(groupBy))
			}
			from, err := parseSince(since)
			if err != nil {
				return err
			}
			q := url.Values{"from": {from.Format(time.RFC3339)}, "groupBy": {groupBy}}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Groups []struct {
					Key      string `json:"key"`
					Calls    int    `json:"calls"`
					Findings int    `json:"findings"`
					Blocked  int    `json:"blocked"`
					Held     int    `json:"held"`
				} `json:"groups"`
				Cut bool `json:"cut"`
			}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, "/api/admin/dlp/stats?"+q.Encode(), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(doc.Groups) == 0 {
				fmt.Fprintln(out, "No findings.")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "KEY\tCALLS\tFINDINGS\tBLOCKED\tHELD")
			for _, g := range doc.Groups {
				fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\n", textsafe.Clean(g.Key), g.Calls, g.Findings, g.Blocked, g.Held)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			if doc.Cut {
				fmt.Fprintln(out, "The window held more than the gateway counts; narrow it with --since.")
			}
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().StringVar(&since, "since", "7d", "How far back: 24h, 7d")
	cmd.Flags().StringVar(&groupBy, "group-by", "class", "class, service, tool, agent or rule")
	return cmd
}

func dlpFeedbackCmd() *cobra.Command {
	var f approvalFlags
	var falsePositive, truePositive bool
	var scope, detector, valueKey, path string
	cmd := &cobra.Command{
		Use:   "feedback <finding-id> --detector D --false-positive|--true-positive [--scope value|tool|path]",
		Short: "Say whether a finding was right",
		Long: `A false positive can stop a value (--scope value, with --value-key from 'dlp hash'),
that value on one tool (--scope tool, with --value-key) or a detector on one
argument path of one tool (--scope path, with --path) from being flagged again,
once an administrator accepts it. The finding holds no value; the gateway
matches by a keyed hash. --detector is the one named in the finding.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if falsePositive == truePositive {
				return errors.New("give exactly one of --false-positive or --true-positive")
			}
			if detector == "" {
				return errors.New("--detector is required: the detector the finding names")
			}
			gatewayScope := map[string]string{"value": "value", "tool": "value_tool", "path": "detector_tool_path"}[scope]
			if gatewayScope == "" {
				return fmt.Errorf("invalid --scope %q: use value, tool or path", textsafe.Clean(scope))
			}
			if scope != "path" && valueKey == "" {
				return errors.New("--scope value and tool need --value-key (print it with `" + brand.Cmd("dlp hash") + "`)")
			}
			if scope == "path" && path == "" {
				return errors.New("--scope path needs --path, the argument path")
			}
			verdict := "true_positive"
			if falsePositive {
				verdict = "false_positive"
			}
			body := map[string]any{"detector": detector, "verdict": verdict, "scope": gatewayScope}
			if valueKey != "" {
				body["valueKey"] = valueKey
			}
			if path != "" {
				body["path"] = path
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			raw, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPost, "/api/dlp/findings/"+url.PathEscape(args[0])+"/feedback", body, nil)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Recorded %s for %s.\n", strings.ReplaceAll(verdict, "_", " "), textsafe.Clean(args[0]))
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().BoolVar(&falsePositive, "false-positive", false, "The finding was not sensitive")
	cmd.Flags().BoolVar(&truePositive, "true-positive", false, "The finding was right")
	cmd.Flags().StringVar(&scope, "scope", "value", "What a false positive covers: value, tool or path")
	cmd.Flags().StringVar(&detector, "detector", "", "The detector the finding names")
	cmd.Flags().StringVar(&valueKey, "value-key", "", "With --scope value or tool: the key from `dlp hash`")
	cmd.Flags().StringVar(&path, "path", "", "With --scope path: the argument path")
	return cmd
}

func dlpHashCmd() *cobra.Command {
	var f approvalFlags
	var detector string
	cmd := &cobra.Command{
		Use:   "hash --detector iban",
		Short: "Print the key to put in a DLP policy for a known value",
		Long: `Reads the value from standard input (or a hidden prompt on a terminal), so it
never appears in shell history, and asks the gateway for its keyed hash. The
value is not stored. Put the key in 'allowValues' to let that value through.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if detector == "" {
				return errors.New("--detector is required")
			}
			value, err := readHashValue(cmd)
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var res struct {
				ValueKey string `json:"valueKey"`
			}
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodPost, "/api/admin/dlp/hash", map[string]any{"detector": detector, "value": value}, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), textsafe.Clean(res.ValueKey))
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().StringVar(&detector, "detector", "", "The detector the value belongs to, such as iban")
	return cmd
}

func readHashValue(cmd *cobra.Command) (string, error) {
	if f, ok := cmd.InOrStdin().(*os.File); ok && isInteractiveTerminal(f) {
		fmt.Fprint(cmd.ErrOrStderr(), "Value (hidden): ")
		v, err := readSecret(f)
		fmt.Fprintln(cmd.ErrOrStderr())
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(v), nil
	}
	data, err := readInput(cmd)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

type dataProfile struct {
	Service    string   `json:"service"`
	Categories []string `json:"categories"`
	Subjects   []string `json:"subjects"`
	Residency  struct {
		Regions []string `json:"regions"`
		Basis   string   `json:"basis"`
	} `json:"residency"`
}

func connectorsProfileCmd() *cobra.Command {
	var f approvalFlags
	var residency, basis string
	cmd := &cobra.Command{
		Use:   "profile <slug> [--set-residency eu --basis org_verified]",
		Short: "Show or set where a connector's data is kept",
		Long: `The data profile says what kind of data a connector carries and where it is
kept, which DLP rules use ("customer data stays in the EU"). Setting the
residency is an administrator's decision and says on what basis it is known:
vendor_docs, vendor_dpa, contract or org_verified. --set-residency takes one
region or several separated by commas (eu, eea, ch, uk, us, global, unknown)
and needs a passkey confirmation.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			path := "/api/admin/connectors/" + url.PathEscape(args[0]) + "/data-profile"
			if cmd.Flags().Changed("set-residency") {
				if err := refuseAgentChange(brand.Cmd("connectors profile --set-residency")); err != nil {
					return err
				}
				if basis == "" {
					return errors.New("--basis is required with --set-residency")
				}
				regions := strings.Split(residency, ",")
				for i := range regions {
					regions[i] = strings.TrimSpace(regions[i])
				}
				if _, err := gatewayWrite(cmd, c, f.jsonOut, http.MethodPut, path, map[string]any{"residency": map[string]any{"regions": regions, "basis": basis}}, nil); err != nil {
					return err
				}
			}
			var doc struct {
				Profile dataProfile `json:"profile"`
			}
			if _, err := gatewayJSON(cmd.Context(), c, http.MethodGet, path, nil, &doc); err != nil {
				var refusal *gatewayRefusal
				if errors.As(err, &refusal) && refusal.Code == "not_found" {
					return fmt.Errorf("no data profile for %q; see `%s`", textsafe.Clean(args[0]), brand.Cmd("connectors"))
				}
				return err
			}
			out := cmd.OutOrStdout()
			p := doc.Profile
			if f.jsonOut {
				return json.NewEncoder(out).Encode(p)
			}
			fmt.Fprintf(out, "%s: %s data, residency %s (%s)\n", textsafe.Clean(p.Service), orDash(textsafe.Clean(strings.Join(p.Categories, ", "))), orDash(textsafe.Clean(strings.Join(p.Residency.Regions, ", "))), orDash(textsafe.Clean(p.Residency.Basis)))
			return nil
		},
	}
	f.bind(cmd, "Print the profile as JSON")
	cmd.Flags().StringVar(&residency, "set-residency", "", "Where the data is kept: one region or several separated by commas")
	cmd.Flags().StringVar(&basis, "basis", "", "How that is known: vendor_docs, vendor_dpa, contract or org_verified")
	return cmd
}

// jsonCompatible turns what YAML decoding gives (maps keyed by anything) into
// values that encode as JSON.
func jsonCompatible(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = jsonCompatible(e)
		}
		return x
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[fmt.Sprint(k)] = jsonCompatible(e)
		}
		return out
	case []any:
		for i, e := range x {
			x[i] = jsonCompatible(e)
		}
		return x
	}
	return v
}

// dlpPolicyChanges lists what applying draft would change in the active
// policy: the top-level sections that differ and the rules added, removed or
// changed.
func dlpPolicyChanges(active json.RawMessage, draft any) []policyfile.Change {
	var before map[string]any
	_ = json.Unmarshal(active, &before)
	raw, _ := json.Marshal(draft)
	var after map[string]any
	_ = json.Unmarshal(raw, &after)
	canonical := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	rulesOf := func(doc map[string]any) map[string]string {
		out := map[string]string{}
		list, _ := doc["rules"].([]any)
		for _, r := range list {
			if rule, ok := r.(map[string]any); ok {
				if id, ok := rule["id"].(string); ok {
					out[id] = canonical(rule)
				}
			}
		}
		return out
	}
	var changes []policyfile.Change
	sections := map[string]bool{}
	for k := range before {
		sections[k] = true
	}
	for k := range after {
		sections[k] = true
	}
	names := make([]string, 0, len(sections))
	for k := range sections {
		if k != "rules" && canonical(before[k]) != canonical(after[k]) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, k := range names {
		changes = append(changes, policyfile.Change{Op: "changed", Path: k})
	}
	was, now := rulesOf(before), rulesOf(after)
	ids := map[string]bool{}
	for id := range was {
		ids[id] = true
	}
	for id := range now {
		ids[id] = true
	}
	ruleIDs := make([]string, 0, len(ids))
	for id := range ids {
		ruleIDs = append(ruleIDs, id)
	}
	sort.Strings(ruleIDs)
	for _, id := range ruleIDs {
		switch {
		case was[id] == "":
			changes = append(changes, policyfile.Change{Op: "added", Path: "rules." + id})
		case now[id] == "":
			changes = append(changes, policyfile.Change{Op: "removed", Path: "rules." + id})
		case was[id] != now[id]:
			changes = append(changes, policyfile.Change{Op: "changed", Path: "rules." + id})
		}
	}
	return changes
}
