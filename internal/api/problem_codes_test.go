package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// writeError replaces a problem whose code is missing from the contract with
// an internal error, so every literal code a refusal uses must be listed.
func TestProblemCodesAreInContract(t *testing.T) {
	checked := 0
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "ent", "gen", "node_modules", "testdata", "web", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal := problemCodeLiteral(node)
			if literal == nil {
				return true
			}
			code, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Errorf("%s: %v", files.Position(literal.Pos()), err)
				return true
			}
			checked++
			if !gen.ProblemCode(code).Valid() {
				t.Errorf("%s: problem code %q is not in ProblemCode in api/openapi.yaml", files.Position(literal.Pos()), code)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 100 {
		t.Fatalf("checked only %d problem codes", checked)
	}
}

// problemCodeLiteral returns the code of problem(status, "code", detail) or
// of Problem{Status: status, Code: "code"}, and nil for any other node.
func problemCodeLiteral(node ast.Node) *ast.BasicLit {
	var value ast.Expr
	switch node := node.(type) {
	case *ast.CallExpr:
		if strings.HasSuffix(strings.ToLower(exprName(node.Fun)), "problem") && len(node.Args) == 3 && isStatus(node.Args[0]) {
			value = node.Args[1]
		}
	case *ast.CompositeLit:
		if !strings.HasSuffix(exprName(node.Type), "Problem") {
			return nil
		}
		status := false
		for _, element := range node.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			switch exprName(pair.Key) {
			case "Status":
				status = true
			case "Code":
				value = pair.Value
			}
		}
		if !status {
			return nil
		}
	}
	literal, ok := value.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return nil
	}
	return literal
}

// isStatus separates HTTP problems from the profile validator's helpers,
// which take a list of problems first.
func isStatus(expr ast.Expr) bool {
	if literal, ok := expr.(*ast.BasicLit); ok {
		return literal.Kind == token.INT
	}
	name := exprName(expr)
	return name == "status" || strings.HasPrefix(name, "Status")
}

func exprName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	}
	return ""
}
