package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/recipes"
	"github.com/patrikmichi/zuano-cli/internal/signing"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

func recipesSearchCmd() *cobra.Command {
	list := recipesListCmd()
	cmd := &cobra.Command{
		Use:   "search <words>",
		Short: "Find recipes by words in their title or use case",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := cmd.Flags().Set("query", strings.Join(args, " ")); err != nil {
				return err
			}
			return list.RunE(cmd, nil)
		},
	}
	cmd.Flags().AddFlagSet(list.Flags())
	_ = cmd.Flags().MarkHidden("query")
	return cmd
}

func recipesStatsCmd() *cobra.Command {
	var f approvalFlags
	var days int
	cmd := &cobra.Command{
		Use:   "stats <id>",
		Short: "How often each version of a recipe was offered, read and followed",
		Long: `Counts for your organisation over the last --days days (30 by default, 90 at most):
how often each version was offered in a search (served) and read in full
(fetched), and, from your own recorded calls, the sessions that followed the
steps in order and whether the last required step worked, with the 95% interval
of the share that worked. They stay 0 where mining of your usage is off.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, err := recipeRef(args[0])
			if err != nil {
				return err
			}
			q := map[string]string{}
			if cmd.Flags().Changed("days") {
				if days < 1 || days > 90 {
					return errors.New("--days is between 1 and 90")
				}
				q["days"] = strconv.Itoa(days)
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Days     int `json:"days"`
				Versions []struct {
					Version     int `json:"version"`
					Served      int `json:"served"`
					Fetched     int `json:"fetched"`
					Followed    int `json:"followed"`
					Succeeded   int `json:"succeeded"`
					Failed      int `json:"failed"`
					SuccessRate *struct {
						Low  float64 `json:"low"`
						High float64 `json:"high"`
					} `json:"successRate"`
					LastDay *string `json:"lastDay"`
				} `json:"versions"`
				Platform *struct {
					PartiesAtLeast     int     `json:"partiesAtLeast"`
					FollowedAtLeast    int     `json:"followedAtLeast"`
					ServedAtLeast      int     `json:"servedAtLeast"`
					SuccessRateAtLeast float64 `json:"successRateAtLeast"`
				} `json:"platform"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, withQuery(recipePath(ref, "/stats"), q), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(doc.Versions) == 0 {
				fmt.Fprintf(out, "No use in the last %d days.\n", doc.Days)
				return nil
			}
			var rows [][]string
			for _, v := range doc.Versions {
				rate, last := "-", "-"
				if v.SuccessRate != nil {
					rate = fmt.Sprintf("%.0f%%-%.0f%%", v.SuccessRate.Low*100, v.SuccessRate.High*100)
				}
				if v.LastDay != nil {
					last = textsafe.Clean(*v.LastDay)
				}
				rows = append(rows, []string{"v" + strconv.Itoa(v.Version), strconv.Itoa(v.Served), strconv.Itoa(v.Fetched), strconv.Itoa(v.Followed), strconv.Itoa(v.Succeeded), strconv.Itoa(v.Failed), rate, last})
			}
			fmt.Fprintf(out, "Last %d days\n", doc.Days)
			printRows(out, []string{"VERSION", "SERVED", "FETCHED", "FOLLOWED", "SUCCEEDED", "FAILED", "SUCCESS RATE", "LAST USE"}, rows)
			if p := doc.Platform; p != nil {
				fmt.Fprintf(out, "\nAcross the platform: at least %d organisations, %d followed sessions, %d offers, %.0f%% succeeded.\n", p.PartiesAtLeast, p.FollowedAtLeast, p.ServedAtLeast, p.SuccessRateAtLeast*100)
			}
			return nil
		},
	}
	f.bind(cmd, "Print the counts as JSON")
	cmd.Flags().IntVar(&days, "days", 0, "Days to count (default 30, at most 90)")
	return cmd
}

func recipesKeysCmd() *cobra.Command {
	var f approvalFlags
	var outFile string
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "The keys recipes are signed with",
		Long: `Reads the public keys the gateway publishes (no sign-in) and prints each with its
fingerprint. --out saves them as the gateway published them, so
` + "`" + brand.Cmd("recipes verify") + "`" + ` can check a saved recipe with no network.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			gw, err := resolveGatewayURLOrFailClosed(f.gatewayURL)
			if err != nil {
				return err
			}
			set, err := recipes.FetchKeys(cmd.Context(), gw)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if outFile != "" {
				raw, err := json.Marshal(map[string]any{"keys": set.Keys})
				if err != nil {
					return err
				}
				if err := os.WriteFile(outFile, append(raw, '\n'), 0o600); err != nil {
					return err
				}
				fmt.Fprintf(out, "Wrote %d keys to %s.\n", len(set.Keys), textsafe.Clean(outFile))
				return nil
			}
			if f.jsonOut {
				raw, _ := json.Marshal(map[string]any{"keys": set.Keys})
				printRaw(out, raw)
				return nil
			}
			var rows [][]string
			for _, k := range set.Keys {
				rows = append(rows, []string{textsafe.Clean(k.KeyID), textsafe.Clean(k.Alg), signing.Fingerprint(signing.Key{PublicKey: k.PublicKey})})
			}
			printRows(out, []string{"KEY", "ALGORITHM", "FINGERPRINT"}, rows)
			return nil
		},
	}
	f.bind(cmd, "Print the keys as JSON")
	cmd.Flags().StringVar(&outFile, "out", "", "Save the keys to a file for `"+brand.Cmd("recipes verify")+"`")
	return cmd
}

func recipesVerifyCmd() *cobra.Command {
	var keysFile, org string
	cmd := &cobra.Command{
		Use:   "verify <recipe.json>",
		Short: "Check a saved recipe's signature without the network",
		Long: `Checks a recipe saved with ` + "`" + brand.Cmd("recipes show --json") + "`" + ` against keys saved with
` + "`" + brand.Cmd("recipes keys --out") + "`" + `. The key comes only from --keys, never from the recipe. An
organisation recipe verifies only for --org. Exits 4 when it does not verify.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if keysFile == "" {
				return errors.New("--keys is required: the file `" + brand.Cmd("recipes keys --out") + "` wrote")
			}
			raw, err := readLimitedFile(args[0], maxBuilderBody)
			if err != nil {
				return err
			}
			keyRaw, err := readLimitedFile(keysFile, maxBuilderBody)
			if err != nil {
				return err
			}
			keys, err := recipes.ParseKeys(keyRaw)
			if err != nil {
				return err
			}
			var head struct {
				Recipe struct {
					ID      string `json:"id"`
					Version int    `json:"version"`
				} `json:"recipe"`
			}
			if err := json.Unmarshal(raw, &head); err != nil || head.Recipe.ID == "" {
				return errors.New("the file is not a recipe as `" + brand.Cmd("recipes show --json") + "` prints it")
			}
			r, v := recipes.Open(raw, recipes.Expect{ID: head.Recipe.ID, Version: head.Recipe.Version, OrgID: org}, func(string) ([]recipes.Key, error) { return keys, nil })
			if !v.Verified {
				fmt.Fprintf(cmd.OutOrStdout(), "signature: NOT VERIFIED: %s\n", textsafe.Strict(v.Reason))
				return &signing.ContentError{Reason: v.Reason}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s v%d: signature verified (%s recipe, key %s)\n", textsafe.Clean(r.ID), r.Version, textsafe.Clean(v.Scope), textsafe.Clean(v.KeyID))
			return nil
		},
	}
	cmd.Flags().StringVar(&keysFile, "keys", "", "Keys saved by `recipes keys --out`")
	cmd.Flags().StringVar(&org, "org", "", "Organisation id an organisation recipe must be signed for")
	return cmd
}

func readLimitedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", textsafe.Clean(path), limit)
	}
	return data, nil
}

var rebaseFields = []string{"title", "useCase", "difficulty", "primaryTools", "relatedTools", "steps", "pitfalls"}

func recipesRebaseCmd() *cobra.Command {
	var f approvalFlags
	var expected int
	var resolve []string
	cmd := &cobra.Command{
		Use:   "rebase <id> --expected-version N [--resolve field=ours|theirs]",
		Short: "Bring your copy of a platform recipe up to the platform's newer version",
		Long: `A part only the platform changed takes the new value, a part only you changed
stays, and a part both changed differently is a conflict: the command lists each
(field, your value, the platform's) and changes nothing. Run it again with
--resolve field=ours or field=theirs for every one. The result is a new draft
version of your copy; it must pass its evaluation before it is served.
--expected-version is the version of your copy you started from. An
administrator's signed-in session only; an agent session is refused.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseAgentChange(brand.Cmd("recipes rebase")); err != nil {
				return err
			}
			ref, err := recipeRef(args[0])
			if err != nil {
				return err
			}
			if expected < 1 {
				return errors.New("--expected-version is required: the version of your copy you started from")
			}
			body := map[string]any{"expectedVersion": expected}
			if len(resolve) > 0 {
				choices := map[string]string{}
				for _, r := range resolve {
					field, side, ok := strings.Cut(r, "=")
					if !ok || (side != "ours" && side != "theirs") || !contains(rebaseFields, field) {
						return fmt.Errorf("--resolve %q: write field=ours or field=theirs, with a field from %s", textsafe.Clean(r), strings.Join(rebaseFields, ", "))
					}
					choices[field] = side
				}
				body["resolve"] = choices
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			status, raw, err := approvalsDo(cmd.Context(), c, controlRequest, http.MethodPost, recipePath(ref, ":rebase"), body)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if status == http.StatusConflict {
				var doc struct {
					Reason    string `json:"reason"`
					Conflicts []struct {
						Field  string `json:"field"`
						Base   any    `json:"base"`
						Ours   any    `json:"ours"`
						Theirs any    `json:"theirs"`
					} `json:"conflicts"`
				}
				if json.Unmarshal(raw, &doc) == nil && doc.Reason == "conflicts" && len(doc.Conflicts) > 0 {
					if f.jsonOut {
						printRaw(out, raw)
					} else {
						fmt.Fprintln(out, "Both you and the platform changed these differently; nothing was changed:")
						sort.Slice(doc.Conflicts, func(i, j int) bool { return doc.Conflicts[i].Field < doc.Conflicts[j].Field })
						for _, k := range doc.Conflicts {
							fmt.Fprintf(out, "\n%s\n  yours:    %s\n  platform: %s\n", textsafe.Clean(k.Field), compactJSON(k.Ours), compactJSON(k.Theirs))
						}
						fmt.Fprintf(out, "\nChoose for each: --resolve %s=ours or =theirs\n", textsafe.Clean(doc.Conflicts[0].Field))
					}
					return &ExitError{Code: 1, Msg: fmt.Sprintf("%d fields need a choice", len(doc.Conflicts))}
				}
			}
			var res struct {
				Recipe struct {
					ID      string `json:"id"`
					Version int    `json:"version"`
					Status  string `json:"status"`
				} `json:"recipe"`
			}
			raw, err = builderResult(cmd, c, f.jsonOut, recipePath(ref, ":rebase"), status, raw, &res)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			fmt.Fprintf(out, "Saved %s as version %d (%s). Evaluate it before it is served.\n", textsafe.Clean(res.Recipe.ID), res.Recipe.Version, textsafe.Clean(res.Recipe.Status))
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().IntVar(&expected, "expected-version", 0, "The version of your copy you started from")
	cmd.Flags().StringArrayVar(&resolve, "resolve", nil, "field=ours or field=theirs for a conflicting part (repeatable)")
	return cmd
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func compactJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	s := textsafe.Strict(string(raw))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

func recipesCandidatesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "candidates", Short: "Recipes proposed from recorded usage"}
	var f approvalFlags
	var status string
	var platform bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List proposed recipes",
		Long: `Lists the recipes mined from your organisation's own usage (an administrator's, on
a plan with private mining). --platform lists the ones mined across organisations
for the platform's recipes, with ranges instead of counts (platform administrators).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := builderAPI + "/recipe-candidates"
			if platform {
				path = builderAPI + "/platform/recipes/candidates"
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc struct {
				Candidates []struct {
					ID       string `json:"id"`
					GoalTool string `json:"goalTool"`
					Title    string `json:"title"`
					Status   string `json:"status"`
					RecipeID string `json:"recipeId"`
					Steps    []any  `json:"steps"`
					Support  *struct {
						Segments int `json:"segments"`
						Callers  int `json:"callers"`
					} `json:"support"`
					Evidence *struct {
						Segments int `json:"segmentsBucket"`
						Orgs     int `json:"orgsBucket"`
					} `json:"evidence"`
				} `json:"candidates"`
			}
			raw, err := builderRequest(cmd, c, f.jsonOut, http.MethodGet, withQuery(path, map[string]string{"status": status}), nil, &doc)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(doc.Candidates) == 0 {
				fmt.Fprintln(out, "No candidates.")
				return nil
			}
			var rows [][]string
			for _, k := range doc.Candidates {
				evidence := "-"
				switch {
				case k.Support != nil:
					evidence = fmt.Sprintf("%d sessions, %d callers", k.Support.Segments, k.Support.Callers)
				case k.Evidence != nil:
					evidence = fmt.Sprintf("%d+ sessions, %d+ organisations", k.Evidence.Segments, k.Evidence.Orgs)
				}
				rows = append(rows, []string{textsafe.Clean(k.ID), textsafe.Strict(k.Title), textsafe.Clean(k.GoalTool), strconv.Itoa(len(k.Steps)), evidence, textsafe.Clean(k.Status), orDash(textsafe.Clean(k.RecipeID))})
			}
			printRows(out, []string{"ID", "TITLE", "GOAL TOOL", "STEPS", "EVIDENCE", "STATUS", "RECIPE"}, rows)
			return nil
		},
	}
	f.bind(list, "Print the candidates as JSON")
	list.Flags().StringVar(&status, "status", "", "pending, accepted or dismissed (published for --platform)")
	list.Flags().BoolVar(&platform, "platform", false, "The candidates mined across organisations (platform administrators)")
	cmd.AddCommand(list)
	return cmd
}
