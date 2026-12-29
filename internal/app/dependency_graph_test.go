package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdmaps "maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const repositoryImportPath = "github.com/gpdl49/bonnyread/"

const restructureData = "testdata/restructure/"

type listedPackage struct {
	ImportPath   string
	Name         string
	ForTest      string
	Imports      []string
	TestImports  []string
	XTestImports []string
	ImportMap    map[string]string
}

type dependencyEdge struct {
	from, to, class string
}

func (edge dependencyEdge) String() string {
	return edge.from + " " + edge.to + " " + edge.class
}

func TestDependencyGraph(t *testing.T) {
	aliases := make(map[string]string)
	for _, row := range readGraphRows(t, "package-aliases.txt", 2) {
		aliases[row[0]] = row[1]
	}
	var exceptions []string
	for _, row := range readGraphRows(t, "exceptions.txt", 3) {
		exceptions = append(exceptions, strings.Join(row, " "))
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	overlay := graphWebOverlay(t, root)
	// The evaluator is its own module and is invisible to the root ./....
	modules := []string{root, dependencyEvaluatorDir(t, root, aliases)}
	graph := make(map[string]listedPackage)
	// Retain the per-build package metadata until extracting edges. One
	// platform can have a different import map or test set from another.
	violations := make(map[dependencyEdge]bool)
	seen := make(map[string]bool)
	problems := make(map[string]bool)
	for _, target := range []struct{ os, arch string }{
		{"linux", "amd64"}, {"darwin", "arm64"}, {"windows", "amd64"},
	} {
		for _, tags := range []string{"", "webui"} {
			for _, race := range []bool{false, true} {
				if race && target.os != "linux" {
					continue
				}
				for _, module := range modules {
					packages, err := listGraphPackages(t.Context(), module, target.os, target.arch, tags, race, overlay)
					if err != nil {
						t.Fatalf("list dependency graph for %s (%s/%s, tags=%q, race=%t): %v", module, target.os, target.arch, tags, race, err)
					}
					clear(graph)
					for _, pkg := range packages {
						graph[pkg.ImportPath] = pkg
					}
					for _, pkg := range packages {
						seen[strings.TrimPrefix(pkg.ImportPath, repositoryImportPath)] = true
						checkPackageEdges(pkg, graph, aliases, violations, problems)
					}
				}
			}
		}
	}
	for _, problem := range slices.Sorted(stdmaps.Keys(problems)) {
		t.Error(problem)
	}
	for _, source := range slices.Sorted(stdmaps.Keys(aliases)) {
		if !seen[source] {
			t.Errorf("stale package alias %s: remove it from %spackage-aliases.txt after moving or deleting the package", source, restructureData)
		}
	}
	for _, problem := range exceptionProblems(violations, exceptions) {
		t.Error(problem)
	}
}

func dependencyEvaluatorDir(t *testing.T, root string, aliases map[string]string) string {
	t.Helper()
	const oldPath = "internal/releaseparser/eval"
	path := "internal/domain/releaseparser/eval"
	if _, legacy := aliases[oldPath]; legacy {
		path = oldPath
	}
	return filepath.Join(root, filepath.FromSlash(path))
}

func graphWebOverlay(t *testing.T, root string) string {
	t.Helper()
	// Go resolves embeds during package listing. Supply one synthetic asset
	// when the frontend is unbuilt. The graph check never compiles or serves it.
	index := filepath.Join(root, "web", "build", "index.html")
	if _, err := os.Stat(index); err == nil {
		return ""
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "index.html")
	if err := os.WriteFile(stub, nil, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{index: stub}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	return overlay
}

func listGraphPackages(ctx context.Context, dir, goos, goarch, tags string, race bool, overlay string) ([]listedPackage, error) {
	args := []string{"list", "-deps", "-test", "-json=ImportPath,Name,ForTest,Imports,TestImports,XTestImports,ImportMap"}
	cgo := "0"
	if race {
		args = append(args, "-race")
		cgo = "1"
	}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, "./...")...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED="+cgo, "GOFLAGS=", "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("%w\n%s", err, exit.Stderr)
		}
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var packages []listedPackage
	for {
		var pkg listedPackage
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				return packages, nil
			}
			return nil, err
		}
		packages = append(packages, pkg)
	}
}

func readGraphRows(t *testing.T, name string, fields int) [][]string {
	t.Helper()
	data, err := os.ReadFile(restructureData + name)
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	var previous string
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		row := strings.Fields(line)
		if len(row) != fields || strings.Join(row, " ") != line || line <= previous {
			t.Fatalf("%s must contain sorted, unique rows with %d fields: %q", name, fields, line)
		}
		if fields == 2 && len(rows) > 0 && rows[len(rows)-1][0] == row[0] {
			t.Fatalf("%s has two destinations for %s", name, row[0])
		}
		rows = append(rows, row)
		previous = line
	}
	return rows
}

func checkPackageEdges(pkg listedPackage, graph map[string]listedPackage, aliases map[string]string, violations map[dependencyEdge]bool, problems map[string]bool) {
	if !strings.HasPrefix(pkg.ImportPath, repositoryImportPath) || pkg.ForTest != "" {
		return
	}
	// Generated test mains import test variants for dispatch. Source imports
	// are checked on the original package in all three metadata lists.
	if pkg.Name == "main" && strings.HasSuffix(pkg.ImportPath, ".test") && graph[strings.TrimSuffix(pkg.ImportPath, ".test")].ImportPath != "" {
		return
	}
	from := canonicalPackage(pkg.ImportPath, aliases)
	if layerOf(from) == "" || (layerOf(from) == "cmd" && pkg.Name != "main") {
		problems[unknownPackage(pkg.ImportPath)] = true
		return
	}
	testMain := " [" + pkg.ImportPath + ".test]"
	for _, imports := range []struct {
		paths   []string
		variant string
		class   string
	}{
		{pkg.Imports, "", "production"},
		{pkg.TestImports, pkg.ImportPath + testMain, "test"},
		{pkg.XTestImports, pkg.ImportPath + "_test" + testMain, "test"},
	} {
		for _, path := range imports.paths {
			mapped := graph[imports.variant].ImportMap[path]
			if mapped == "" {
				mapped = pkg.ImportMap[path]
			}
			if mapped != "" {
				path = mapped
			}
			actual, _, synthetic := strings.Cut(path, " [")
			if synthetic && actual == graph[path].ForTest+"_test" {
				actual = graph[path].ForTest
			}
			if !strings.HasPrefix(actual, repositoryImportPath) {
				continue
			}
			to := canonicalPackage(actual, aliases)
			if layerOf(to) == "" || (layerOf(to) == "cmd" && graph[actual].Name != "main") {
				problems[unknownPackage(actual)] = true
				continue
			}
			if imports.class == "production" && !parserImportAllowed(from, to) {
				problems[fmt.Sprintf("forbidden production parser import %s -> %s", from, to)] = true
			}
			if from != to && !dependencyAllowed(from, to) {
				violations[dependencyEdge{from, to, imports.class}] = true
			}
		}
	}
}

func canonicalPackage(path string, aliases map[string]string) string {
	path = strings.TrimPrefix(path, repositoryImportPath)
	if target, ok := aliases[path]; ok {
		return target
	}
	return path
}

func layerOf(path string) string {
	switch {
	case path == "internal/app":
		return "app"
	case strings.HasPrefix(path, "cmd/"):
		return "cmd"
	case path == "api":
		return "schema"
	case path == "web":
		return "web"
	case path == "internal/api" || strings.HasPrefix(path, "internal/api/"):
		return "api"
	}
	for _, layer := range []string{"platform", "domain", "kinds"} {
		if strings.HasPrefix(path, "internal/"+layer+"/") {
			return layer
		}
	}
	return ""
}

func dependencyAllowed(from, to string) bool {
	source, target := layerOf(from), layerOf(to)
	switch target {
	case "app":
		return source == "cmd"
	case "api", "schema":
		return source == "api" || source == "app" || source == "cmd"
	case "web":
		return source == "app" || source == "cmd"
	case "kinds":
		if source == "kinds" {
			return strings.SplitN(from, "/", 4)[2] == strings.SplitN(to, "/", 4)[2]
		}
		return source == "app" || source == "cmd"
	case "domain":
		return source != "platform" && source != "schema" && source != "web"
	case "platform":
		return source != "schema" && source != "web"
	default:
		return false
	}
}

func unknownPackage(path string) string {
	return fmt.Sprintf("unknown package %s: put it in its architectural layer or correct an existing legacy alias", path)
}

func exceptionProblems(violations map[dependencyEdge]bool, exceptions []string) []string {
	remaining := make(map[string]bool, len(exceptions))
	for _, exception := range exceptions {
		remaining[exception] = true
	}
	var problems []string
	for edge := range violations {
		id := edge.String()
		if !remaining[id] {
			problems = append(problems, "new forbidden import "+id+": remove the import or depend on an interface in a permitted layer")
		}
		delete(remaining, id)
	}
	for id := range remaining {
		problems = append(problems, "stale exception "+id+": remove the row from "+restructureData+"exceptions.txt")
	}
	slices.Sort(problems)
	return problems
}

// Only the adapter can call the parser implementations in production.
// The app and the offline evaluator are composition roots for the adapter.
func parserImportAllowed(from, to string) bool {
	const adapter = "internal/domain/releaseparser/arr"
	switch {
	case to == adapter:
		return from == "internal/app" || from == "internal/domain/releaseparser/eval"
	case strings.HasPrefix(to, adapter+"/"):
		return from == adapter || from == to
	default:
		return true
	}
}
