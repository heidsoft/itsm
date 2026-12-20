package layering

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Existing backend-ci runs internal/layering. Derive the user edges from Ent
// so a newly generated relation cannot silently fall outside the guard.
func userEdges(root string) (map[string]bool, error) {
	paths, err := filepath.Glob(filepath.Join(root, "ent", "*_query.go"))
	if err != nil {
		return nil, err
	}
	edges := map[string]bool{}
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !strings.HasPrefix(fn.Name.Name, "With") {
				continue
			}
			for _, p := range fn.Type.Params.List {
				variadic, ok := p.Type.(*ast.Ellipsis)
				if !ok {
					continue
				}
				cb, ok := variadic.Elt.(*ast.FuncType)
				if !ok || len(cb.Params.List) != 1 {
					continue
				}
				ptr, ok := cb.Params.List[0].Type.(*ast.StarExpr)
				if ok && ident(ptr.X) == "UserQuery" {
					edges[fn.Name.Name] = true
				}
			}
		}
	}
	for _, name := range []string{"WithUser", "WithCreator", "WithUploader", "WithAssignee", "WithRequester", "WithMembers"} {
		if !edges[name] {
			return nil, fmt.Errorf("missing Ent user edge %s", name)
		}
	}
	return edges, nil
}

func ident(x ast.Expr) string {
	if id, ok := x.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// Only accept a direct restriction on the actual callback parameter.
// Helpers, conditionals, OR expressions and unrelated queries need review.
func scopedEdge(call *ast.CallExpr, pkg string) bool {
	if len(call.Args) != 1 || pkg == "" {
		return false
	}
	fn, ok := call.Args[0].(*ast.FuncLit)
	if !ok || len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) != 1 || len(fn.Body.List) != 1 {
		return false
	}
	param := fn.Type.Params.List[0].Names[0]
	stmt, ok := fn.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	where, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := where.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Where" || ident(sel.X) != param.Name {
		return false
	}
	for _, arg := range where.Args {
		pred, ok := arg.(*ast.CallExpr)
		if !ok || len(pred.Args) != 1 {
			continue
		}
		field, ok := pred.Fun.(*ast.SelectorExpr)
		if !ok || ident(field.X) != pkg || (field.Sel.Name != "TenantID" && field.Sel.Name != "TenantIDEQ") {
			continue
		}
		if id, ok := field.X.(*ast.Ident); !ok || id.Obj != nil {
			continue
		}
		if ident(pred.Args[0]) == "tenantID" && param.Name != "tenantID" {
			return true
		}
	}
	return false
}

func userClient(x ast.Expr) bool {
	switch v := ast.Unparen(x).(type) {
	case *ast.SelectorExpr:
		return v.Sel.Name == "User"
	case *ast.Ident:
		if v.Obj != nil {
			if field, ok := v.Obj.Decl.(*ast.Field); ok {
				if ptr, ok := field.Type.(*ast.StarExpr); ok {
					typ, ok := ptr.X.(*ast.SelectorExpr)
					return ok && typ.Sel.Name == "UserClient"
				}
			}
			if assign, ok := v.Obj.Decl.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
				sel, ok := ast.Unparen(assign.Rhs[0]).(*ast.SelectorExpr)
				return ok && sel.Sel.Name == "User"
			}
		}
	}
	return false
}

func enrichmentSites(path string, src []byte, edges map[string]bool) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	pkg := ""
	for _, imp := range file.Imports {
		if imp.Path.Value == strconv.Quote("itsm-backend/ent/user") {
			pkg = "user"
			if imp.Name != nil {
				pkg = imp.Name.Name
			}
		}
	}
	var sites []string
	for _, decl := range file.Decls {
		name := "<init>"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			name = fn.Name.Name
			if fn.Recv != nil {
				var recv bytes.Buffer
				if err := format.Node(&recv, fset, fn.Recv.List[0].Type); err != nil {
					return nil, err
				}
				name = recv.String() + "." + name
			}
		}
		// Track method values as well as calls, including get := c.User.Get.
		calls := map[*ast.SelectorExpr]*ast.CallExpr{}
		ast.Inspect(decl, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
					calls[sel] = call
				}
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			call := calls[sel]
			method := sel.Sel.Name
			bare := (method == "Get" || method == "GetX") && userClient(sel.X)
			if !bare && (!edges[method] || (call != nil && scopedEdge(call, pkg))) {
				return true
			}
			var expr ast.Expr = sel
			if call != nil {
				expr = call
			}
			var buf bytes.Buffer
			if err == nil {
				err = format.Node(&buf, fset, expr)
			}
			pos := fset.PositionFor(sel.Sel.Pos(), false)
			sum := sha256.Sum256(buf.Bytes())
			sites = append(sites, fmt.Sprintf("%s:%d:%d %s %s %x", path, pos.Line, pos.Column, name, method, sum[:12]))
			return true
		})
	}
	return sites, err
}

func scanEnrichment(root string, edges map[string]bool) ([]string, error) {
	var sites []string
	for _, dir := range []string{"handlers", "internal", "service", "router", "middleware"} {
		count := 0
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			hits, err := enrichmentSites(filepath.ToSlash(rel), data, edges)
			if err != nil {
				return err
			}
			count++
			sites = append(sites, hits...)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if count == 0 {
			return nil, fmt.Errorf("no production Go files in %s", dir)
		}
	}
	return sites, nil
}

func verifySites(sites []string, manifest string) error {
	pending := map[string]bool{}
	for _, line := range strings.Split(manifest, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || strings.TrimSpace(fields[1]) == "" || strings.TrimSpace(fields[2]) == "" || pending[fields[0]] {
			return fmt.Errorf("invalid or duplicate exception: %s", line)
		}
		pending[fields[0]] = true
	}
	var invalid []string
	for _, site := range sites {
		if !pending[site] {
			invalid = append(invalid, "unreviewed "+site)
		}
		delete(pending, site)
	}
	for site := range pending {
		invalid = append(invalid, "retire "+site)
	}
	if len(invalid) > 0 {
		return fmt.Errorf("tenant enrichment review required:\n%s", strings.Join(invalid, "\n"))
	}
	return nil
}

func TestReadFaceEnrichmentScopeRatchet(t *testing.T) {
	root := filepath.Join("..", "..")
	edges, err := userEdges(root)
	if err != nil {
		t.Fatal(err)
	}
	sites, err := scanEnrichment(root, edges)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/user_enrichment_exceptions.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifySites(sites, string(data)); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d reviewed legacy sites, %d user edge names", len(sites), len(edges))
}

func TestReadFaceEnrichmentScanner(t *testing.T) {
	edges, err := userEdges("../..")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, body string
		want       int
	}{
		{"bare", "c.User.Get(ctx,id); q.WithUser(); q.WithUploader();q.WithCreator()", 4},
		{"method value", "get:=c.User.Get; get(ctx,id)", 1},
		{"typed client", "_ = func(u *ent.UserClient){u.Get(ctx,id)}", 1},
		{"alias", "u := c.User; u.GetX(ctx,id)", 1},
		{"multiline", "c.User.\nGet /* comment */ (ctx,id)", 1},
		{"otherEdges", "q.WithMembers();q.WithRequester();q.WithUsers();q.WithMspUser()", 4},
		{"projection", "q.WithCreator(func(u *ent.UserQuery){u.Select(user.FieldID)})", 1},
		{"empty", "q.WithUser(func(u *ent.UserQuery){})", 1},
		{"other query", "q.WithUser(func(u *ent.UserQuery){x.Where(user.TenantID(tenantID))})", 1},
		{"conditional", "q.WithUploader(func(u *ent.UserQuery){if ok {u.Where(user.TenantID(tenantID))}})", 1},
		{"disjunction", "q.WithUser(func(u *ent.UserQuery){u.Where(user.Or(user.TenantID(tenantID),user.Active(true)))})", 1},
		{"literal tenant", "q.WithCreator(func(u *ent.UserQuery){u.Where(user.TenantID(1))})", 1},
		{"request tenant", "q.WithCreator(func(u *ent.UserQuery){u.Where(user.TenantID(req.TenantID))})", 1},
		{"shadow", "user := other; q.WithCreator(func(u *ent.UserQuery){u.Where(user.TenantID(tenantID))})", 1},
		{"helper", "q.WithUser(filter())", 1},
		{"scoped", "q.WithCreator(func(u *ent.UserQuery){u.Where(user.TenantIDEQ(tenantID),user.ActiveEQ(true))})", 0},
		{"ordinary", "c.User.Query().Where(user.TenantID(tenantID)).Only(ctx); c.Ticket.Get(ctx,id)", 0},
		{"data", `_ = "c.User.Get(ctx,id)" // q.WithUser()`, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package fixture\nimport \"itsm-backend/ent/user\"\nfunc f(tenantID int){" + tc.body + "\n}"
			sites, err := enrichmentSites("fixture.go", []byte(src), edges)
			if err != nil || len(sites) != tc.want {
				t.Fatalf("got %v %v, want %d", sites, err, tc.want)
			}
		})
	}
}

func TestReadFaceEnrichmentExceptions(t *testing.T) {
	scan := func(expr string) []string {
		hits, err := enrichmentSites("same.go", []byte("package fixture; func f(){c.User.Get(ctx,"+expr+")}"), nil)
		if err != nil || len(hits) != 1 {
			t.Fatalf("invalid fixture: %v %v", hits, err)
		}
		return hits
	}
	old := scan("id")
	entry := old[0] + "\tworkflow\tlegacy audit actor\n"
	if verifySites(nil, "") != nil || verifySites(old, entry) != nil {
		t.Fatal("valid or empty baseline rejected")
	}
	if verifySites(scan("otherID"), entry) == nil || verifySites(nil, entry) == nil || verifySites(old, entry+entry) == nil || verifySites(old, "") == nil {
		t.Fatal("replaced, stale, duplicate or new site accepted")
	}
}

func TestReadFaceEnrichmentScanBoundary(t *testing.T) {
	root := t.TempDir()
	if _, err := scanEnrichment(root, nil); err == nil {
		t.Fatal("missing source tree accepted")
	}
	for _, dir := range []string{"handlers", "internal", "service", "router", "middleware"} {
		dir = filepath.Join(root, dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"real.go", "sample_test.go"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("package fixture; func f(){ c.User.Get(ctx,id) }"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	hits, err := scanEnrichment(root, nil)
	if err != nil || len(hits) != 5 {
		t.Fatalf("bad coverage: %v %v", hits, err)
	}
	if _, err := enrichmentSites("bad.go", []byte("package"), nil); err == nil {
		t.Fatal("parse error ignored")
	}
}
