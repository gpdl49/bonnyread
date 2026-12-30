package egress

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

func TestTrackerHTTPUsesEgress(t *testing.T) {
	const root = ".."
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		// The recorder is a standalone fixture tool. Production client
		// constructors live in egress and are exercised by the route matrix.
		if entry.IsDir() {
			if rel == "egress" || entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || rel == "cardigann/engine/record.go" {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		imports := make(map[string]string)
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			switch importPath {
			case "net/http", "github.com/gpdl49/bonnyread/internal/platform/httpx":
				name := filepath.Base(importPath)
				if spec.Name != nil {
					name = spec.Name.Name
				}
				if name == "." {
					t.Errorf("%s: dot import of %s prevents checking tracker routing", rel, importPath)
				}
				imports[name] = importPath
			}
		}
		for _, decl := range file.Decls {
			function := ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				function = fn.Name.Name
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := selector.X.(*ast.Ident)
				if !ok {
					return true
				}
				if bypassesTrackerEgress(imports[pkg.Name], selector.Sel.Name, rel, function) {
					t.Errorf("%s:%d uses %s.%s outside tracker egress", rel, fset.Position(node.Pos()).Line, pkg.Name, selector.Sel.Name)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func bypassesTrackerEgress(importPath, name, file, function string) bool {
	switch importPath {
	case "net/http":
		switch name {
		case "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm", "ProxyFromEnvironment":
			return true
		}
		// TestOutboundHTTPConstruction checks direct Client or Transport construction.
	case "github.com/gpdl49/bonnyread/internal/platform/httpx":
		switch name {
		case "New":
			// This client downloads definitions, rather than querying trackers.
			return file != "managed/definition_feeds.go" || function != "definitionClient"
		case "NewWithEgress":
			// The legacy fixture's metadata endpoint uses the metadata route.
			return file != "acquisition.go" || function != "NewWithEgress"
		}
	}
	return false
}
