package app

import (
	"slices"
	"strings"
	"testing"
)

func TestDependencyGraphDirections(t *testing.T) {
	for _, fixture := range []struct {
		from, to  string
		permitted bool
	}{
		{"internal/platform/lease", "internal/domain/library", false},
		{"internal/platform/lease", "internal/kinds/movie", false},
		{"internal/platform/lease", "internal/api", false},
		{"internal/platform/lease", "internal/app", false},
		{"internal/platform/lease", "api", false},
		{"internal/domain/library", "internal/kinds/tv", false},
		{"internal/domain/library", "internal/api/gen", false},
		{"internal/domain/library", "internal/app", false},
		{"internal/kinds/movie", "internal/kinds/tv/importplan", false},
		{"internal/kinds/tv/importplan", "internal/kinds/movie", false},
		{"internal/kinds/tv", "internal/api/gen", false},
		{"internal/kinds/tv", "internal/app", false},
		{"internal/api/requestadapter", "internal/kinds/tv", false},
		{"internal/api/requestadapter", "internal/app", false},
		{"internal/platform/store/ent", "internal/domain/acquisition", false},
		{"internal/platform/store/schema", "internal/domain/acquisition", false},
		{"internal/kinds/tv", "internal/kinds/tv/importplan", true},
		{"internal/kinds/tv/importplan", "internal/kinds/tv", true},
		{"internal/domain/library", "internal/platform/store/ent", true},
		{"internal/api", "internal/api/gen", true},
		{"internal/api", "api", true},
		{"internal/api", "internal/domain/library", true},
		{"internal/app", "internal/kinds/tv", true},
		{"internal/app", "internal/api/gen", true},
		{"cmd/bonnyread", "internal/app", true},
		{"cmd/bonnyread", "internal/api", true},
	} {
		t.Run(fixture.from+"->"+fixture.to, func(t *testing.T) {
			if got := dependencyAllowed(fixture.from, fixture.to); got != fixture.permitted {
				t.Fatalf("permitted = %t, want %t", got, fixture.permitted)
			}
		})
	}
}

func TestDependencyGraphPackageMetadata(t *testing.T) {
	path := func(s string) string { return repositoryImportPath + "internal/" + s }
	platform, domain := path("metrics"), path("library")
	variant := domain + " [" + platform + ".test]"
	external := platform + "_test [" + platform + ".test]"
	packages := []listedPackage{
		{ImportPath: platform, Name: "metrics", Imports: []string{"fmt", "github.com/other/mod", domain},
			TestImports: []string{domain}, XTestImports: []string{platform, "example.org/library"}},
		{ImportPath: external, ForTest: platform, ImportMap: map[string]string{"example.org/library": variant}},
		{ImportPath: variant, ForTest: platform, Imports: []string{path("app")}},
		{ImportPath: platform + ".test", Name: "main", Imports: []string{external}},
		{ImportPath: domain, Name: "library"},
		{ImportPath: path("unknown"), Name: "unknown"},
		{ImportPath: path("metrics/settings"), Name: "settings"},
		{ImportPath: path("metrics_testable"), Name: "metrics_testable"},
		{ImportPath: path("platform/health"), Name: "health", XTestImports: []string{domain}},
	}
	graph := make(map[string]listedPackage)
	for _, pkg := range packages {
		graph[pkg.ImportPath] = pkg
	}
	aliases := map[string]string{
		"internal/metrics": "internal/platform/metrics",
		"internal/library": "internal/domain/library",
	}
	violations := make(map[dependencyEdge]bool)
	problems := make(map[string]bool)
	for _, pkg := range packages {
		checkPackageEdges(pkg, graph, aliases, violations, problems)
	}
	// The legacy production edge matches its canonical exception. The same
	// endpoints in tests still need their own exact exception.
	diagnostics := exceptionProblems(violations, []string{
		"internal/platform/metrics internal/domain/library production",
		"internal/platform/metrics internal/domain/unused test",
	})
	want := []string{
		"new forbidden import internal/platform/health internal/domain/library test",
		"new forbidden import internal/platform/metrics internal/domain/library test",
		"stale exception internal/platform/metrics internal/domain/unused test",
	}
	if len(diagnostics) != len(want) {
		t.Fatalf("diagnostics = %v, want %v", diagnostics, want)
	}
	for i, prefix := range want {
		if !strings.HasPrefix(diagnostics[i], prefix+": ") {
			t.Errorf("diagnostic = %q, want prefix %q and a fix", diagnostics[i], prefix)
		}
	}
	for _, name := range []string{"unknown", "metrics/settings", "metrics_testable"} {
		if !problems[unknownPackage(path(name))] {
			t.Errorf("missing unknown package diagnostic for %s: %v", name, problems)
		}
	}
	if len(problems) != 3 {
		t.Errorf("unexpected package diagnostics: %v", problems)
	}
	// Reverse the classification to prove a test exception cannot cover a
	// newly introduced production import.
	diagnostics = exceptionProblems(violations, []string{
		"internal/platform/health internal/domain/library test",
		"internal/platform/metrics internal/domain/library test",
	})
	if !slices.Equal(diagnostics, []string{
		"new forbidden import internal/platform/metrics internal/domain/library production: remove the import or depend on an interface in a permitted layer",
	}) {
		t.Errorf("test exception covered production import: %v", diagnostics)
	}
}

func TestDependencyGraphParserImports(t *testing.T) {
	const parser = "internal/domain/releaseparser"
	const caller = "internal/domain/evaluation/evaluate"
	for _, test := range []struct {
		from, to string
		allowed  bool
	}{
		{caller, parser, true},
		{caller, parser + "/arr", false},
		{caller, parser + "/arr/movie", false},
		{"internal/app", parser + "/arr/tv", false},
		{"internal/platform/plugins", parser + "/arr/movie", false},
		{"internal/app", parser + "/arr", true},
		{parser + "/eval", parser + "/arr", true},
		{parser + "/arr", parser + "/arr/movie", true},
		{parser + "/arr", parser + "/arr/tv", true},
	} {
		if got := parserImportAllowed(test.from, test.to); got != test.allowed {
			t.Errorf("%s -> %s allowed = %t, want %t", test.from, test.to, got, test.allowed)
		}
	}
}
