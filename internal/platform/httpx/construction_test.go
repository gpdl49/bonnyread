package httpx

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOutboundHTTPConstruction(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	allowed := map[string]bool{
		"cmd/aliasids/main.go":                                   true, // developer tool
		"cmd/bonnyread/healthcheck.go":                           true, // local health probe
		"internal/domain/acquisition/cardigann/engine/record.go": true, // developer tool
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "submodules", "vendor":
				return filepath.SkipDir
			}
			if rel == "internal/platform/httpx" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || allowed[rel] {
			return nil
		}

		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			name, _ := strconv.Unquote(spec.Path.Value)
			if name != "net/http" {
				continue
			}
			qualifier := "http"
			if spec.Name != nil {
				qualifier = spec.Name.Name
			}
			ast.Inspect(file, func(node ast.Node) bool {
				var typ ast.Expr
				switch expr := node.(type) {
				case *ast.CompositeLit:
					typ = expr.Type
				case *ast.CallExpr:
					if fn, ok := expr.Fun.(*ast.Ident); ok && fn.Name == "new" && len(expr.Args) == 1 {
						typ = expr.Args[0]
					}
				case *ast.ValueSpec:
					if len(expr.Values) == 0 {
						typ = expr.Type
					}
				case *ast.TypeSpec:
					typ = expr.Type // prevent aliases from bypassing the check
				case *ast.TypeAssertExpr:
					if httpMember(expr.X, qualifier, "DefaultTransport") {
						typ = expr.Type
						if pointer, ok := typ.(*ast.StarExpr); ok {
							typ = pointer.X
						}
					}
				}
				if httpMember(typ, qualifier, "Client") || httpMember(typ, qualifier, "Transport") {
					t.Errorf("%s:%d constructs an HTTP client or transport outside httpx", rel, fset.Position(node.Pos()).Line)
				}
				return true
			})
			break
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func httpMember(expr ast.Expr, qualifier, name string) bool {
	if qualifier == "." {
		id, ok := expr.(*ast.Ident)
		return ok && id.Name == name
	}
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == qualifier
}
