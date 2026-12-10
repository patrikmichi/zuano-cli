package cli

import (
	"context"
	"net/http"
	"net/url"

	"encoding/json"
	"errors"
	"fmt"
	"github.com/patrikmichi/zuano-cli/internal/client"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/brand"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// maxSearchLimit is the most results the gateway's search_tools returns.
const maxSearchLimit = 50

type foundTool struct {
	Tool         string `json:"tool"`
	Description  string `json:"description"`
	Risk         string `json:"risk"`
	ReadOnly     bool   `json:"readOnly"`
	Source       string `json:"source,omitempty"`
	Alternatives int    `json:"alternatives,omitempty"`
	Verified     bool   `json:"verified,omitempty"`
}

type searchOutcome struct {
	Tools       []foundTool `json:"tools"`
	Total       int         `json:"total"`
	Unconnected []struct {
		Tool        string `json:"tool"`
		App         string `json:"app"`
		Description string `json:"description"`
		Risk        string `json:"risk"`
	} `json:"unconnected"`
	UnconnectedTotal int `json:"unconnectedTotal"`
	Recipes          []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"recipes"`
	Skills []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"skills"`
	Hint string `json:"hint"`
}

// SearchCmd returns `zuano search`: the gateway's tool search, ranked, with the
// risk of each tool, so a person or a script finds a tool without listing every
// service's tools.
func SearchCmd() *cobra.Command {
	var f approvalFlags
	var connectors []string
	var with []string
	var limit int
	var catalog bool
	var market string
	cmd := &cobra.Command{
		Use:   "search <what you want to do>",
		Short: "Find tools by what they do, ranked, with their risk",
		Long: `Ranks the tools you can call, across your services, by name, description and
what the service does, and prints each as <service>.<tool> with its risk (read,
write, destructive or outward). It is the same search an agent gets from the
gateway, so it lists nothing you could not call. --catalog also searches apps in
the catalog you have not connected; they need ` + "`" + brand.Cmd("connect") + "`" + ` before they run.

  zuano search "create invoice"
  zuano search "list events" --connectors google-workspace,slack --limit 5`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.TrimSpace(strings.Join(args, " "))
			if query == "" || len(query) > 500 {
				return errors.New("the query is 1 to 500 characters")
			}
			if cmd.Flags().Changed("limit") && (limit < 1 || limit > maxSearchLimit) {
				return fmt.Errorf("--limit is between 1 and %d", maxSearchLimit)
			}
			if market != "" && len(market) != 2 {
				return errors.New("--market is a two-letter country code")
			}
			include := []string{}
			for _, w := range with {
				if w != "recipes" && w != "skills" {
					return fmt.Errorf("--with takes recipes and skills, not %q", textsafe.Clean(w))
				}
				include = append(include, w)
			}
			args2 := map[string]any{"query": query, "include": include}
			if len(connectors) > 0 {
				args2["connectors"] = connectors
			}
			if cmd.Flags().Changed("limit") {
				args2["limit"] = limit
			}
			if catalog {
				args2["catalog"] = true
			}
			if market != "" {
				args2["market"] = market
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			raw, err := searchTools(cmd.Context(), c, args2)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			var res searchOutcome
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("the gateway's search answer is not readable: %w", err)
			}
			if len(res.Tools) == 0 && len(res.Unconnected) == 0 && len(res.Recipes) == 0 && len(res.Skills) == 0 {
				fmt.Fprintln(out, "Nothing matched.")
				if res.Hint != "" {
					fmt.Fprintln(out, textsafe.Strict(res.Hint))
				}
				return nil
			}
			if len(res.Tools) == 0 && len(res.Unconnected) == 0 {
				fmt.Fprintln(out, "No tools matched.")
			}
			var rows [][]string
			for _, t := range res.Tools {
				name := textsafe.Clean(t.Tool)
				if t.Verified {
					name += " (verified)"
				}
				rows = append(rows, []string{name, textsafe.Clean(t.Risk), textsafe.Strict(t.Description)})
			}
			if len(rows) > 0 {
				printRows(out, []string{"TOOL", "RISK", "DESCRIPTION"}, rows)
				if res.Total > len(res.Tools) {
					fmt.Fprintf(out, "\n%d more match; narrow it with --connectors or ask for more with --limit.\n", res.Total-len(res.Tools))
				}
			}
			if len(res.Unconnected) > 0 {
				fmt.Fprintln(out, "\nNot connected yet:")
				var unconnected [][]string
				for _, t := range res.Unconnected {
					unconnected = append(unconnected, []string{textsafe.Clean(t.Tool), textsafe.Clean(t.App), textsafe.Clean(t.Risk), textsafe.Strict(t.Description)})
				}
				printRows(out, []string{"TOOL", "APP", "RISK", "DESCRIPTION"}, unconnected)
			}
			for _, r := range res.Recipes {
				fmt.Fprintf(out, "\nRecipe %s: %s (`%s`)\n", textsafe.Clean(r.ID), textsafe.Strict(r.Title), brand.Cmd("recipes show "+textsafe.Clean(r.ID)))
			}
			for _, s := range res.Skills {
				fmt.Fprintf(out, "\nSkill %s: %s (`%s`)\n", textsafe.Clean(s.ID), textsafe.Strict(s.Name), brand.Cmd("skill install "+textsafe.Clean(s.ID)))
			}
			return nil
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().StringSliceVar(&connectors, "connectors", nil, "Only these services, such as clockify,slack")
	cmd.Flags().IntVar(&limit, "limit", 0, "At most this many results (default 10, at most "+strconv.Itoa(maxSearchLimit)+")")
	cmd.Flags().BoolVar(&catalog, "catalog", false, "Also search apps you have not connected")
	cmd.Flags().StringVar(&market, "market", "", "Only apps made for this country, as a two-letter code")
	cmd.Flags().StringSliceVar(&with, "with", nil, "Also offer recipes and skills: recipes, skills")
	return cmd
}

// searchTools answers a tool search from GET /api/v1/tools/search, the route
// made for scripts and the CLI, and falls back to the search_tools MCP tool on a
// gateway without the route (404) and for a search that also asks for recipes or
// skills, which only the tool carries. Both answer with the same document.
func searchTools(ctx context.Context, c *client.Client, args map[string]any) (json.RawMessage, error) {
	if include, _ := args["include"].([]string); len(include) > 0 {
		return gatewayToolResult(ctx, c, "search_tools", args)
	}
	q := url.Values{}
	q.Set("q", fmt.Sprint(args["query"]))
	if n, ok := args["limit"].(int); ok {
		q.Set("limit", strconv.Itoa(n))
	}
	if ids, ok := args["connectors"].([]string); ok && len(ids) > 0 {
		q.Set("connectors", strings.Join(ids, ","))
	}
	if catalog, _ := args["catalog"].(bool); catalog {
		q.Set("catalog", "true")
	}
	if market, ok := args["market"].(string); ok && market != "" {
		q.Set("market", market)
	}
	status, raw, err := approvalsDo(ctx, c, controlRequest, http.MethodGet, "/api/v1/tools/search?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	switch {
	case status == http.StatusNotFound:
		return gatewayToolResult(ctx, c, "search_tools", args)
	case status != http.StatusOK:
		return nil, gatewayStatusError(status, raw)
	}
	return raw, nil
}

// gatewayToolResult calls one of the gateway's own tools on the aggregate MCP
// endpoint and returns the JSON the tool answered with.
func gatewayToolResult(parent context.Context, c *client.Client, tool string, arguments map[string]any) (json.RawMessage, error) {
	ctx, cancel, err := requestContext(parent, controlRequest)
	if err != nil {
		return nil, err
	}
	defer cancel()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
	if err != nil {
		return nil, err
	}
	resp, err := c.MCPPostWith(ctx, "/api/mcp", body, nil)
	if err != nil {
		return nil, timeoutCause(ctx, fmt.Errorf("POST /api/mcp: %w", err))
	}
	defer resp.Body.Close()
	respBody, err := readMCPResponse(ctx, c, "/api/mcp", resp, maxToolCallResponseBytes, nil)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errTokenRevoked
	}
	env, envErr := decodeMCPEnvelope(respBody)
	if refusal := policyRefusal(respBody, env); refusal != nil {
		return nil, refusal
	}
	if envErr != nil {
		return nil, fmt.Errorf("%s failed (%d): %w", tool, resp.StatusCode, envErr)
	}
	if env.Error != nil {
		return nil, fmt.Errorf("%s failed (code %d): %s%s", tool, env.Error.Code, textsafe.Clean(env.Error.Message), client.RequestIDNote())
	}
	if env.Result.IsError {
		return nil, fmt.Errorf("%s failed: %s", tool, renderContentBlocks(env.Result.Content))
	}
	for _, block := range env.Result.Content {
		if text, ok := contentBlockText(block); ok && json.Valid([]byte(text)) {
			return json.RawMessage(text), nil
		}
	}
	return nil, fmt.Errorf("%s answered nothing readable", tool)
}
