// Command gateway-routes lists the HTTP routes of the gateway's API tree, one
// "METHOD /path" per line, where {} is one path segment and {*} the rest.
//
//	go run ./scripts/gateway-routes -gateway <gateway checkout>          # rewrite the fixture
//	go run ./scripts/gateway-routes -gateway <gateway checkout> -check   # fail when it is out of date
package main

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	exported = regexp.MustCompile(`export\s+(?:async\s+function|const)\s+(GET|POST|PUT|PATCH|DELETE)\b`)
	reexport = regexp.MustCompile(`export\s*\{[^}]*\b(GET|POST|PUT|PATCH|DELETE)\b`)
	// reexportBlock is the whole braces of an export list, and method a verb in it.
	reexportBlock = regexp.MustCompile(`export\s*\{[^}]*\}`)
	method        = regexp.MustCompile(`\b(?:GET|POST|PUT|PATCH|DELETE)\b`)
	catchAll      = regexp.MustCompile(`\[\.\.\.\w+\]`)
	param         = regexp.MustCompile(`\[\w+\]`)
	group         = regexp.MustCompile(`/\([^/]+\)`)
)

// notFoundHandler is one handler that only answers apiNotFound, bare or
// wrapped in the observability helper: export const GET = w('/x', () => apiNotFound());
var notFoundHandler = regexp.MustCompile(`export\s+const\s+(?:GET|POST|PUT|PATCH|DELETE)\s*=\s*(?:\w+\([^()]*?,\s*)?\(\)\s*=>\s*apiNotFound\(\)\)?\s*;`)

// onlyNotFound reports a route file whose every handler answers apiNotFound:
// the catch-alls that give an unknown address a JSON 404. They serve nothing,
// and listing them would make every /api/x/... address look served.
func onlyNotFound(src string) bool {
	rest := notFoundHandler.ReplaceAllString(src, "")
	return rest != src && !exported.MatchString(rest) && !reexport.MatchString(rest)
}

func routes(gateway string) ([]string, error) {
	seen := map[string]bool{}
	base := filepath.Join(gateway, "app")
	for _, root := range []string{"app/api", "app/m"} {
		err := filepath.WalkDir(filepath.Join(gateway, root), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != "route.ts" {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if onlyNotFound(string(src)) {
				return nil
			}
			rel, err := filepath.Rel(base, filepath.Dir(path))
			if err != nil {
				return err
			}
			p := "/" + filepath.ToSlash(rel)
			p = catchAll.ReplaceAllString(p, "{*}")
			p = param.ReplaceAllString(p, "{}")
			p = group.ReplaceAllString(p, "")
			for _, m := range exported.FindAllStringSubmatch(string(src), -1) {
				seen[m[1]+" "+p] = true
			}
			for _, block := range reexportBlock.FindAllString(string(src), -1) {
				for _, m := range method.FindAllString(block, -1) {
					seen[m+" "+p] = true
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	sort.Strings(out)
	return out, nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run writes or checks the route list and returns the exit status.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gateway-routes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	gateway := fs.String("gateway", "", "path of the gateway checkout (the directory holding app/)")
	fixture := fs.String("out", "internal/cli/testdata/contracts/gateway-routes.txt", "the route list")
	check := fs.Bool("check", false, "compare instead of writing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *gateway == "" {
		fmt.Fprintln(stderr, "gateway-routes: -gateway is required")
		return 2
	}
	list, err := routes(*gateway)
	if err != nil {
		fmt.Fprintln(stderr, "gateway-routes:", err)
		return 1
	}
	want := strings.Join(list, "\n") + "\n"
	if !*check {
		if err := os.WriteFile(*fixture, []byte(want), 0o644); err != nil {
			fmt.Fprintln(stderr, "gateway-routes:", err)
			return 1
		}
		fmt.Fprintf(stdout, "wrote %d routes to %s\n", len(list), *fixture)
		return 0
	}
	have, err := os.ReadFile(*fixture)
	if err != nil {
		fmt.Fprintln(stderr, "gateway-routes:", err)
		return 1
	}
	if string(have) != want {
		fmt.Fprintf(stderr, "gateway-routes: %s is out of date; run: go run ./scripts/gateway-routes -gateway %s\n", *fixture, *gateway)
		return 1
	}
	return 0
}
