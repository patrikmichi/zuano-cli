package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/client"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// column is one table column: a header and the field it shows, as a dotted
// path into the row.
type column struct{ header, field string }

// fieldText reads a dotted path out of a decoded JSON object as text.
func fieldText(row map[string]any, path string) string {
	var cur any = row
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return "-"
		}
		if cur, ok = m[part]; !ok {
			return "-"
		}
	}
	switch v := cur.(type) {
	case nil:
		return "-"
	case string:
		if v == "" {
			return "-"
		}
		return textsafe.Clean(v)
	case float64:
		return fmt.Sprintf("%g", v)
	case bool:
		return fmt.Sprintf("%t", v)
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			parts[i] = fmt.Sprint(x)
		}
		return textsafe.Clean(strings.Join(parts, ", "))
	}
	raw, _ := json.Marshal(cur)
	return textsafe.Clean(string(raw))
}

// printTable writes rows with the given columns.
func printTable(out io.Writer, rows []map[string]any, cols []column) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	headers := make([]string, len(cols))
	for i, c := range cols {
		headers[i] = c.header
	}
	fmt.Fprintln(tw, strings.Join(headers, "\t"))
	for _, r := range rows {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = fieldText(r, c.field)
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	_ = tw.Flush()
}

// printObject writes an object as sorted "key: value" lines.
func printObject(out io.Writer, obj map[string]any) {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(out, "%s: %s\n", textsafe.Clean(k), fieldText(obj, k))
	}
}

// listCommand builds a read-only command that GETs path, takes the array under
// key and prints it as a table.
func listCommand(use, short, path, key, empty string, cols []column, extra func(*cobra.Command) func() string) *cobra.Command {
	var f approvalFlags
	var query func() string
	var cursor string
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			p := path
			if query != nil {
				p += query()
			}
			if cursor != "" {
				p = withCursor(p, cursor)
			}
			raw, rows, more, err := listAllPages(cmd.Context(), c, p, key)
			if err != nil {
				return err
			}
			warnCutShort(cmd, more)
			out := cmd.OutOrStdout()
			if f.jsonOut {
				printRaw(out, raw)
				return nil
			}
			if len(rows) == 0 {
				fmt.Fprintln(out, empty)
				return nil
			}
			printTable(out, rows, cols)
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Start after this cursor, to continue a list that stopped at the page limit")
	if extra != nil {
		query = extra(cmd)
	}
	return cmd
}

// withCursor sets the cursor query parameter of path, replacing any it has.
func withCursor(path, cursor string) string {
	base, query, _ := strings.Cut(path, "?")
	q, _ := url.ParseQuery(query)
	q.Set("cursor", cursor)
	return base + "?" + q.Encode()
}

// warnCutShort says on standard error that a list stopped at the page limit,
// and how to go on. The table or JSON on standard output is complete up to there.
func warnCutShort(cmd *cobra.Command, more string) {
	if more != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "The list is cut short after %d pages; continue with --cursor %s\n", maxListPages, textsafe.Clean(more))
	}
}

// maxListPages bounds how many pages a list command follows.
const maxListPages = 50

// listAllPages reads a list answer, {items, next_cursor}, and follows the
// cursor to the end. A gateway that predates that shape named the array after
// what it lists (legacyKey). raw is what --json prints: the answer itself for
// one page, and for several one document {items, next_cursor} holding every
// row, with the cursor set only if the page limit stopped the walk.
func listAllPages(ctx context.Context, c *client.Client, path, legacyKey string) (raw []byte, rows []map[string]any, more string, err error) {
	seen := map[string]bool{}
	if _, q, _ := strings.Cut(path, "?"); q != "" {
		if v, _ := url.ParseQuery(q); v.Get("cursor") != "" {
			seen[v.Get("cursor")] = true
		}
	}
	target := path
	pages, last := 1, ""
	for page := 0; page < maxListPages; page++ {
		var doc map[string]json.RawMessage
		body, err := gatewayJSON(ctx, c, http.MethodGet, target, nil, &doc)
		if err != nil {
			return nil, nil, "", err
		}
		if raw == nil {
			raw = body
		}
		var got []map[string]any
		if items, ok := doc["items"]; ok {
			_ = json.Unmarshal(items, &got)
		} else {
			_ = json.Unmarshal(doc[legacyKey], &got)
		}
		rows = append(rows, got...)
		var next string
		if n, ok := doc["next_cursor"]; ok {
			var s *string
			if json.Unmarshal(n, &s) == nil && s != nil {
				next = *s
			}
		}
		if next == "" {
			return joinedPages(raw, rows, pages, ""), rows, "", nil
		}
		if seen[next] {
			return nil, nil, "", fmt.Errorf("the gateway answered with a cursor it had already given (%s); stopping so the same page is not read again", textsafe.Clean(next))
		}
		seen[next] = true
		target = withCursor(path, next)
		pages = page + 2
		last = next
	}
	return joinedPages(raw, rows, pages, last), rows, last, nil
}

// joinedPages is the first page's answer when it was the only one, and one
// document with every row otherwise.
func joinedPages(first []byte, rows []map[string]any, pages int, cursor string) []byte {
	if pages <= 1 {
		return first
	}
	doc := map[string]any{"items": rows, "next_cursor": nil}
	if cursor != "" {
		doc["next_cursor"] = cursor
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return first
	}
	return out
}

// showCommand builds a command that GETs path/<arg> and prints the object
// under key.
func showCommand(use, short, path, key string) *cobra.Command {
	var f approvalFlags
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			var doc map[string]json.RawMessage
			raw, err := gatewayJSON(cmd.Context(), c, http.MethodGet, path+"/"+url.PathEscape(args[0]), nil, &doc)
			if err != nil {
				return err
			}
			if f.jsonOut {
				printRaw(cmd.OutOrStdout(), raw)
				return nil
			}
			var obj map[string]any
			_ = json.Unmarshal(doc[key], &obj)
			printObject(cmd.OutOrStdout(), obj)
			return nil
		},
	}
	f.bind(cmd, "Print the response body unchanged")
	return cmd
}
