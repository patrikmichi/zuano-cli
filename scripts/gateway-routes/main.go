// Command gateway-routes lists the HTTP routes of the gateway's API tree, one
// "METHOD /path" per line, where {} is one path segment and {*} the rest.
//
//	go run ./scripts/gateway-routes -gateway <gateway checkout>          # rewrite the fixture
//	go run ./scripts/gateway-routes -gateway <gateway checkout> -check   # fail when it is out of date
package main

import (
	"flag"
	"fmt"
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
	catchAll = regexp.MustCompile(`\[\.\.\.\w+\]`)
	param    = regexp.MustCompile(`\[\w+\]`)
	group    = regexp.MustCompile(`/\([^/]+\)`)
)

// onlyNotFound reports a route file whose every handler answers apiNotFound:
// the catch-alls that give an unknown address a JSON 404. They serve nothing,
// and listing them would make every /api/x/... address look served.
func onlyNotFound(src string) bool {
	handlers := len(exported.FindAllString(src, -1)) + len(reexport.FindAllString(src, -1))
	return handlers > 0 && strings.Count(src, "apiNotFound()") == handlers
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
			for _, re := range []*regexp.Regexp{exported, reexport} {
				for _, m := range re.FindAllStringSubmatch(string(src), -1) {
					seen[m[1]+" "+p] = true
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

func main() {
	gateway := flag.String("gateway", "", "path of the gateway checkout (the directory holding app/)")
	fixture := flag.String("out", "internal/cli/testdata/contracts/gateway-routes.txt", "the route list")
	check := flag.Bool("check", false, "compare instead of writing")
	flag.Parse()
	if *gateway == "" {
		fmt.Fprintln(os.Stderr, "gateway-routes: -gateway is required")
		os.Exit(2)
	}
	list, err := routes(*gateway)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway-routes:", err)
		os.Exit(1)
	}
	want := strings.Join(list, "\n") + "\n"
	if !*check {
		if err := os.WriteFile(*fixture, []byte(want), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "gateway-routes:", err)
			os.Exit(1)
		}
		fmt.Printf("wrote %d routes to %s\n", len(list), *fixture)
		return
	}
	have, err := os.ReadFile(*fixture)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway-routes:", err)
		os.Exit(1)
	}
	if string(have) != want {
		fmt.Fprintf(os.Stderr, "gateway-routes: %s is out of date; run: go run ./scripts/gateway-routes -gateway %s\n", *fixture, *gateway)
		os.Exit(1)
	}
}
