package cli

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// schemaNode is a JSON Schema node of the gateway's OpenAPI document.
type schemaNode = map[string]any

// openAPIComponents holds the document's shared schemas, for $ref.
func openAPIComponents(t *testing.T) map[string]any {
	t.Helper()
	var doc struct {
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(openAPIBytes(t), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Components.Schemas
}

func resolveSchema(components map[string]any, n schemaNode) schemaNode {
	for i := 0; i < 10; i++ {
		ref, ok := n["$ref"].(string)
		if !ok {
			return n
		}
		next, _ := components[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		if next == nil {
			return schemaNode{}
		}
		n = next
	}
	return n
}

// goShape is the part of a Go type that decides what JSON it can decode.
type goShape struct {
	kind   string // string, number, bool, object, array, any
	fields map[string]goShape
	elem   *goShape
}

type typeIndex struct {
	named map[string]ast.Expr
	// custom are the types that decode themselves, so their fields say nothing.
	custom map[string]bool
}

func (ix typeIndex) shape(e ast.Expr, depth int) goShape {
	if depth > 6 {
		return goShape{kind: "any"}
	}
	switch x := e.(type) {
	case *ast.Ident:
		switch x.Name {
		case "string":
			return goShape{kind: "string"}
		case "bool":
			return goShape{kind: "bool"}
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64":
			return goShape{kind: "number"}
		case "any":
			return goShape{kind: "any"}
		}
		if ix.custom[x.Name] {
			return goShape{kind: "any"}
		}
		if t, ok := ix.named[x.Name]; ok {
			return ix.shape(t, depth+1)
		}
		return goShape{kind: "any"}
	case *ast.StarExpr:
		return ix.shape(x.X, depth+1)
	case *ast.ArrayType:
		el := ix.shape(x.Elt, depth+1)
		return goShape{kind: "array", elem: &el}
	case *ast.MapType:
		el := ix.shape(x.Value, depth+1)
		return goShape{kind: "object", elem: &el}
	case *ast.InterfaceType:
		return goShape{kind: "any"}
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Name == "time" && x.Sel.Name == "Time" {
			return goShape{kind: "string"}
		}
		return goShape{kind: "any"}
	case *ast.StructType:
		fields := map[string]goShape{}
		for _, f := range x.Fields.List {
			name := ""
			if f.Tag != nil {
				tag := strings.Trim(f.Tag.Value, "`")
				if i := strings.Index(tag, `json:"`); i >= 0 {
					name, _, _ = strings.Cut(tag[i+6:strings.Index(tag[i+6:], `"`)+i+6], ",")
				}
			}
			if name == "-" {
				continue
			}
			sh := ix.shape(f.Type, depth+1)
			if name == "" {
				if len(f.Names) == 0 && sh.kind == "object" { // an embedded struct
					for k, v := range sh.fields {
						fields[k] = v
					}
				}
				continue
			}
			fields[name] = sh
		}
		return goShape{kind: "object", fields: fields}
	}
	return goShape{kind: "any"}
}

func schemaKinds(components map[string]any, n schemaNode) (kinds map[string]bool, alts []schemaNode) {
	n = resolveSchema(components, n)
	kinds = map[string]bool{}
	switch t := n["type"].(type) {
	case string:
		kinds[t] = true
	case []any:
		for _, v := range t {
			if s, ok := v.(string); ok {
				kinds[s] = true
			}
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if list, ok := n[key].([]any); ok {
			for _, a := range list {
				if m, ok := a.(map[string]any); ok {
					alts = append(alts, m)
				}
			}
		}
	}
	return kinds, alts
}

// compare lists where the Go type cannot decode what the schema says the
// gateway sends, or reads a field the gateway never sends.
func compare(components map[string]any, sh goShape, n schemaNode, path string, depth int) []string {
	if depth > 8 || sh.kind == "any" {
		return nil
	}
	n = resolveSchema(components, n)
	kinds, alts := schemaKinds(components, n)
	if len(alts) > 0 && sh.kind == "object" && sh.elem == nil {
		// A union of objects: the CLI's one struct may read any alternative's fields.
		merged := map[string]any{}
		onlyObjects := true
		for _, a := range alts {
			ak, _ := schemaKinds(components, a)
			props, _ := resolveSchema(components, a)["properties"].(map[string]any)
			if !ak["object"] {
				onlyObjects = false
			}
			for k, v := range props {
				if _, dup := merged[k]; !dup {
					merged[k] = v
				}
			}
		}
		if onlyObjects {
			return compare(components, sh, schemaNode{"type": "object", "properties": merged}, path, depth+1)
		}
	}
	if len(alts) > 0 {
		var all [][]string
		for _, a := range alts {
			p := compare(components, sh, a, path, depth+1)
			if len(p) == 0 {
				return nil
			}
			all = append(all, p)
		}
		// Not one alternative fits: the shortest list of problems is the closest.
		sort.Slice(all, func(i, j int) bool { return len(all[i]) < len(all[j]) })
		return all[0]
	}
	if allOf, ok := n["allOf"].([]any); ok {
		var out []string
		for _, a := range allOf {
			if m, ok := a.(map[string]any); ok {
				out = append(out, compare(components, sh, m, path, depth+1)...)
			}
		}
		return out
	}
	if len(kinds) == 0 {
		return nil
	}
	want := map[string][]string{"string": {"string"}, "bool": {"boolean"}, "number": {"number", "integer"}, "object": {"object"}, "array": {"array"}}[sh.kind]
	fits := false
	for _, w := range want {
		fits = fits || kinds[w]
	}
	if !fits {
		keys := make([]string, 0, len(kinds))
		for k := range kinds {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return []string{fmt.Sprintf("%s: the CLI reads a %s, the gateway sends %s", path, sh.kind, strings.Join(keys, "|"))}
	}
	var out []string
	switch sh.kind {
	case "array":
		if items, ok := n["items"].(map[string]any); ok && sh.elem != nil {
			out = append(out, compare(components, *sh.elem, items, path+"[]", depth+1)...)
		}
	case "object":
		props, _ := n["properties"].(map[string]any)
		if sh.elem != nil {
			if ap, ok := n["additionalProperties"].(map[string]any); ok {
				out = append(out, compare(components, *sh.elem, ap, path+"{}", depth+1)...)
			}
			return out
		}
		names := make([]string, 0, len(sh.fields))
		for k := range sh.fields {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			prop, ok := props[name].(map[string]any)
			if !ok {
				// Sent in requests, never in answers.
				if len(props) > 0 && !strings.HasSuffix(path+"."+name, ".grants[].principal_email") {
					out = append(out, fmt.Sprintf("%s.%s: the CLI reads a field the gateway does not send", path, name))
				}
				continue
			}
			out = append(out, compare(components, sh.fields[name], prop, path+"."+name, depth+1)...)
		}
	}
	return out
}

type decodeSite struct {
	where, method, path string
	shape               goShape
	// bodyKeys are the keys of the request body when it is a map literal.
	bodyKeys []string
}

// mapLiteralKeys lists the string keys of a map literal passed as a request
// body; it is nil for anything else.
func mapLiteralKeys(e ast.Expr) []string {
	cl, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	if _, isMap := cl.Type.(*ast.MapType); !isMap {
		return nil
	}
	var keys []string
	for _, el := range cl.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if lit, ok := kv.Key.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if k, err := strconv.Unquote(lit.Value); err == nil {
					keys = append(keys, k)
				}
			}
		}
	}
	return keys
}

// decodeSites finds the typed responses the CLI reads through gatewayJSON and
// gatewayWrite: the method, the path and the Go type of the variable decoded into.
func decodeSites(t *testing.T) []decodeSite {
	t.Helper()
	loadPathConsts(t)
	fset := token.NewFileSet()
	var files []*ast.File
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		files = append(files, f)
		return perr
	})
	if err != nil {
		t.Fatal(err)
	}
	ix := typeIndex{named: map[string]ast.Expr{}, custom: map[string]bool{}}
	for _, f := range files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv != nil && fn.Name.Name == "UnmarshalJSON" && len(fn.Recv.List) == 1 {
				recv := fn.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					ix.custom[id.Name] = true
				}
			}
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
				for _, s := range g.Specs {
					ts := s.(*ast.TypeSpec)
					ix.named[ts.Name.Name] = ts.Type
				}
			}
		}
	}
	var sites []decodeSite
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			sites = append(sites, fnSites(fset, fn, ix)...)
		}
	}
	return sites
}

func fnSites(fset *token.FileSet, fn *ast.FuncDecl, ix typeIndex) []decodeSite {
	vars := map[string]ast.Expr{}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			if x.Type != nil {
				for _, name := range x.Names {
					vars[name.Name] = x.Type
				}
			}
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE && len(x.Lhs) == len(x.Rhs) {
				for i, l := range x.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						if cl, ok := x.Rhs[i].(*ast.CompositeLit); ok && cl.Type != nil {
							vars[id.Name] = cl.Type
						}
					}
				}
			}
		}
		return true
	})
	var sites []decodeSite
	type request struct{ method, path string }
	var requests []request
	var decoded []ast.Expr
	ast.Inspect(fn, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		// A function that makes one request and decodes the answer by hand.
		if id, ok := call.Fun.(*ast.Ident); ok {
			var mi, pi int
			switch id.Name {
			case "approvalsDo":
				mi, pi = 3, 4
			case "gatewayExchange", "gatewayRequest":
				mi, pi = 2, 3
			default:
				mi = -1
			}
			if mi >= 0 && len(call.Args) > pi {
				if sel, ok := call.Args[mi].(*ast.SelectorExpr); ok {
					if text, _, ok := pathParts(call.Args[pi]); ok {
						text, _, _ = strings.Cut(text, "?")
						requests = append(requests, request{strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method")), strings.ReplaceAll(text, dynamicPart, "x")})
					}
				}
			}
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && len(call.Args) > 0 {
			last := call.Args[len(call.Args)-1]
			if (sel.Sel.Name == "Unmarshal" || sel.Sel.Name == "DecodeJSON" || sel.Sel.Name == "Decode") && len(call.Args) <= 2 {
				if un, ok := last.(*ast.UnaryExpr); ok && un.Op == token.AND {
					decoded = append(decoded, un.X)
				}
			}
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok {
			return true
		}
		var methodArg, pathArg, outArg, bodyArg ast.Expr
		switch {
		case id.Name == "gatewayJSON" && len(call.Args) == 6:
			methodArg, pathArg, bodyArg, outArg = call.Args[2], call.Args[3], call.Args[4], call.Args[5]
		case id.Name == "gatewayWrite" && len(call.Args) == 7:
			methodArg, pathArg, bodyArg, outArg = call.Args[3], call.Args[4], call.Args[5], call.Args[6]
		default:
			return true
		}
		sel, ok := methodArg.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		text, _, ok := pathParts(pathArg)
		if ok {
			p, _, _ := strings.Cut(text, "?")
			if keys := mapLiteralKeys(bodyArg); keys != nil {
				sites = append(sites, decodeSite{where: fset.Position(call.Pos()).String(), method: strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method")), path: strings.ReplaceAll(p, dynamicPart, "x"), bodyKeys: keys})
			}
		}
		un, ok := outArg.(*ast.UnaryExpr)
		if !ok || un.Op != token.AND {
			return true
		}
		vid, ok := un.X.(*ast.Ident)
		if !ok || vars[vid.Name] == nil {
			return true
		}
		text, _, ok = pathParts(pathArg)
		if !ok {
			return true
		}
		text, _, _ = strings.Cut(text, "?")
		sites = append(sites, decodeSite{
			where:  fset.Position(call.Pos()).String(),
			method: strings.ToUpper(strings.TrimPrefix(sel.Sel.Name, "Method")),
			path:   strings.ReplaceAll(text, dynamicPart, "x"),
			shape:  ix.shape(vars[vid.Name], 0),
		})
		return true
	})
	if len(requests) == 1 {
		for _, d := range decoded {
			if vid, ok := d.(*ast.Ident); ok && vars[vid.Name] != nil {
				sites = append(sites, decodeSite{where: fset.Position(d.Pos()).String(), method: requests[0].method, path: requests[0].path, shape: ix.shape(vars[vid.Name], 0)})
			}
		}
	}
	return sites
}

// differingRoutes are routes whose command still reads or sends a shape the
// gateway's schema does not have. A listed prefix hides the differences of its
// route from the tests below; each entry fails TestDifferingRoutesStillDiffer
// once its route no longer differs, so the list can only shrink.
var differingRoutes = []string{
	"/api/skills/from-session",
}

// projectVariantRoutes serve two shapes from one path: a project's server key
// gets the one the OpenAPI document describes, an organization's member the
// one the CLI uses (the gateway's createTypedTriggerSchema,
// createEndpointSchema and createSubscriptionSchema). The document says
// nothing about the second, so these routes are not compared with it.
var projectVariantRoutes = []string{
	"POST /api/v1/triggers",
	"POST /api/v1/webhooks/endpoints",
	"POST /api/v1/webhooks/subscriptions",
}

func isDifferingRoute(method, path string) bool {
	for _, d := range append(slices.Clone(differingRoutes), projectVariantRoutes...) {
		m, p, hasMethod := strings.Cut(d, " ")
		if !hasMethod {
			m, p = "", d
		}
		if (m == "" || m == method) && strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// What the CLI decodes from a gateway answer must be what the OpenAPI document
// says the gateway sends: the wrong kind of value fails the whole decode, and a
// field the gateway never sends is silently empty.
func TestDecodedResponsesMatchTheGatewaysSchemas(t *testing.T) {
	doc := loadOpenAPI(t)
	components := openAPIComponents(t)
	var problems []string
	differing := map[string]int{}
	checked := 0
	for _, s := range decodeSites(t) {
		if s.bodyKeys != nil {
			continue
		}
		op, _, found := doc.operationFor(s.method, s.path)
		if !found {
			continue
		}
		// A route may answer in more than one way (200 or 202); the type has to
		// fit at least one of them.
		var best []string
		fitted := false
		for _, status := range []string{"200", "201", "202"} {
			r, ok := op.Responses[status]
			if !ok || r.Content["application/json"].Schema == nil {
				continue
			}
			p := compare(components, s.shape, r.Content["application/json"].Schema, "", 0)
			if !fitted || len(p) < len(best) {
				best, fitted = p, true
			}
		}
		if !fitted {
			continue
		}
		checked++
		for _, p := range best {
			if isDifferingRoute(s.method, s.path) {
				differing[s.method+" "+s.path]++
				continue
			}
			problems = append(problems, fmt.Sprintf("%s %s %s: %s", s.where, s.method, s.path, p))
		}
	}
	for _, d := range differingRoutes {
		m, p, hasMethod := strings.Cut(d, " ")
		if !hasMethod {
			m, p = "", d
		}
		found := false
		for k := range differing {
			km, kp, _ := strings.Cut(k, " ")
			found = found || ((m == "" || m == km) && strings.HasPrefix(kp, p))
		}
		if !found && !requestDiffers(t, d) {
			t.Errorf("%s no longer differs from the gateway's schema: remove it from differingRoutes", d)
		}
	}
	if checked < 30 {
		t.Errorf("only %d decode sites were matched to an operation", checked)
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("%d differences between what the CLI decodes and what the gateway sends:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// A request body must name only fields the gateway's schema has: its schemas
// are strict, so an unknown key is a 400.
func runRequestBodyCheck(t *testing.T) []string {
	t.Helper()
	doc := loadOpenAPI(t)
	components := openAPIComponents(t)
	var raw struct {
		Paths map[string]map[string]struct {
			RequestBody struct {
				Content map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPIBytes(t), &raw); err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, s := range decodeSites(t) {
		if s.bodyKeys == nil {
			continue
		}
		_, template, found := doc.operationFor(s.method, s.path)
		if !found {
			continue
		}
		content, ok := raw.Paths[template][strings.ToLower(s.method)].RequestBody.Content["application/json"]
		if !ok {
			continue
		}
		sch := resolveSchema(components, content.Schema)
		props, _ := sch["properties"].(map[string]any)
		if props == nil {
			props = map[string]any{}
			_, alts := schemaKinds(components, sch)
			for _, a := range alts {
				p, _ := resolveSchema(components, a)["properties"].(map[string]any)
				for k, v := range p {
					props[k] = v
				}
			}
		}
		if len(props) == 0 {
			continue
		}
		for _, k := range s.bodyKeys {
			if _, ok := props[k]; !ok {
				if isDifferingRoute(s.method, s.path) {
					requestDifferences[s.method+" "+s.path]++
					continue
				}
				problems = append(problems, fmt.Sprintf("%s %s %s: the body names %q, which the gateway does not take", s.where, s.method, s.path, k))
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func TestRequestBodiesNameOnlyFieldsTheGatewayAccepts(t *testing.T) {
	if problems := runRequestBodyCheck(t); len(problems) > 0 {
		t.Errorf("%d request fields the gateway does not take:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// requestDifferences counts, per route, the request fields the gateway does not
// take, for the routes listed in differingRoutes.
var requestDifferences = map[string]int{}

// requestDiffers reports whether a listed route has request fields the gateway
// does not take (filled in by TestRequestBodiesNameOnlyFieldsTheGatewayAccepts).
func requestDiffers(t *testing.T, entry string) bool {
	t.Helper()
	m, p, hasMethod := strings.Cut(entry, " ")
	if !hasMethod {
		m, p = "", entry
	}
	runRequestBodyCheck(t)
	for k := range requestDifferences {
		km, kp, _ := strings.Cut(k, " ")
		if (m == "" || m == km) && strings.HasPrefix(kp, p) {
			return true
		}
	}
	return false
}
