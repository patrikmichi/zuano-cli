package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// pathParts flattens a string expression into its literal text, standing a
// placeholder for every dynamic part. ok is false for an expression that has
// no literal start.
func pathParts(e ast.Expr) (text string, dynamic, ok bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false, false
		}
		s, err := strconv.Unquote(x.Value)
		return s, false, err == nil
	case *ast.Ident:
		if v, ok := pathConsts[x.Name]; ok {
			return v, false, true
		}
		return "", true, false
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false, false
		}
		l, ld, lok := pathParts(x.X)
		if !lok {
			return "", false, false
		}
		r, rd, rok := pathParts(x.Y)
		if !rok {
			return l + dynamicPart, true, true
		}
		return l + r, ld || rd || false, true
	case *ast.CallExpr:
		if sel, isSel := x.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
			if f, _, fok := pathParts(x.Args[0]); fok {
				return replaceVerbs(f), true, true
			}
		}
	}
	return "", true, false
}

// pathConsts are the package's string constants, so a path built from one is
// still a path the test can check.
var pathConsts = map[string]string{}

// loadPathConsts reads the string constants of every non-test file.
func loadPathConsts(t *testing.T) {
	t.Helper()
	fset := token.NewFileSet()
	_ = filepath.WalkDir(filepath.Join("..", "..", "internal", "cli"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
				for _, spec := range g.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i < len(vs.Values) {
							if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if v, err := strconv.Unquote(lit.Value); err == nil {
									pathConsts[name.Name] = v
								}
							}
						}
					}
				}
			}
		}
		return nil
	})
}

func replaceVerbs(f string) string {
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		if f[i] == '%' && i+1 < len(f) {
			b.WriteString(dynamicPart)
			i++
			continue
		}
		b.WriteByte(f[i])
	}
	return b.String()
}

type routeUse struct {
	where, method, path string
	dynamic             bool
}

// gatewayPathUses finds every gateway path the CLI's own code names, with the
// HTTP method when it sits next to one.
func gatewayPathUses(t *testing.T) []routeUse {
	t.Helper()
	loadPathConsts(t)
	var uses []routeUse
	fset := token.NewFileSet()
	err := filepath.WalkDir(filepath.Join("..", "..", "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		withMethod := map[ast.Expr]string{}
		ast.Inspect(f, func(n ast.Node) bool {
			call, isCall := n.(*ast.CallExpr)
			if !isCall {
				return true
			}
			for i, a := range call.Args {
				if sel, isSel := a.(*ast.SelectorExpr); isSel {
					if id, isID := sel.X.(*ast.Ident); isID && id.Name == "http" && strings.HasPrefix(sel.Sel.Name, "Method") && i+1 < len(call.Args) {
						withMethod[call.Args[i+1]] = strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method"))
					}
				}
			}
			return true
		})
		seen := map[ast.Expr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			e, isExpr := n.(ast.Expr)
			if !isExpr || seen[e] {
				return true
			}
			text, dyn, ok := pathParts(e)
			if !ok || !(strings.HasPrefix(text, "/api/") || text == "/api") {
				return true
			}
			ast.Inspect(e, func(sub ast.Node) bool {
				if se, isSub := sub.(ast.Expr); isSub && se != e {
					seen[se] = true
				}
				return true
			})
			text, _, _ = strings.Cut(text, "?")
			uses = append(uses, routeUse{where: fset.Position(e.Pos()).String(), method: withMethod[e], path: strings.TrimRight(text, "/"), dynamic: dyn})
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return uses
}

// pendingGatewayRoutes are routes the CLI calls that the gateway does not
// serve yet; each command that uses one says so instead of failing on a 404.
// An entry fails TestPendingGatewayRoutesAreStillMissing as soon as the route
// is in gateway-routes.txt, so the list cannot outlive the gap.
var pendingGatewayRoutes = []string{
	"GET /api/v1/connectors/custom",
	"GET /api/v1/connectors/custom/{}",
	"GET /api/v1/connectors/custom/{}/versions",
	"POST /api/v1/connectors/custom/{}/disable",
	"GET /api/v1/connectors/custom/{}/export",
}

func pendingRoutes() []gatewayRoute {
	var out []gatewayRoute
	for _, p := range pendingGatewayRoutes {
		method, path, _ := strings.Cut(p, " ")
		out = append(out, gatewayRoute{method: method, path: path})
	}
	return out
}

func TestPendingGatewayRoutesAreStillMissing(t *testing.T) {
	served := map[string]bool{}
	for _, r := range gatewayRoutes(t) {
		served[r.method+" "+r.path] = true
	}
	for _, p := range pendingGatewayRoutes {
		if served[p] {
			t.Errorf("the gateway now serves %s: remove it from pendingGatewayRoutes", p)
		}
	}
}

// A gateway path in the CLI's source must be one the gateway serves, with the
// method it is called with. A path that is only the start of a longer one, such
// as a base shared by several calls, must be the start of a served route.
func TestEveryGatewayPathInTheCLIIsServedByTheGateway(t *testing.T) {
	routes := gatewayRoutes(t)
	var bad []string
	pending := pendingRoutes()
	for _, u := range gatewayPathUses(t) {
		served := false
		for _, r := range pending {
			if (u.method == "" || r.method == u.method) && r.matches(u.path, false) {
				served = true
			}
		}
		for _, r := range routes {
			if (u.method == "" || r.method == u.method) && r.matches(u.path, u.method == "") {
				served = true
				break
			}
		}
		if !served {
			bad = append(bad, u.where+": "+u.method+" "+u.path)
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("paths the gateway does not serve:\n%s", strings.Join(bad, "\n"))
	}
}
