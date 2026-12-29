package projectkeys

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultBuildHasNoProjectKeys(t *testing.T) {
	for _, source := range Sources {
		if Has(source) {
			t.Fatalf("%s: a default build must not carry a project key", source)
		}
		if _, ok := Key(source); ok {
			t.Fatalf("%s: Key reported a key in a default build", source)
		}
		attribution, ok := AttributionFor(source)
		if !ok || !Known(source) || attribution.Name == "" || !strings.HasPrefix(attribution.URL, "https://") || attribution.Notice == "" {
			t.Fatalf("%s: incomplete attribution %+v", source, attribution)
		}
	}
	if Has("acoustid") || Known("acoustid") {
		t.Fatal("unknown sources have no project key slot")
	}
}

func TestKeyReadsTheLinkerValue(t *testing.T) {
	previous := tvdb
	t.Cleanup(func() { tvdb = previous })
	tvdb = "synthetic-project-key"
	if !Has(TVDB) || Has(TMDb) {
		t.Fatal("Has does not follow the build-time values")
	}
	if key, ok := Key(TVDB); !ok || key != "synthetic-project-key" {
		t.Fatal("Key did not return the build-time value")
	}
}

// TestOnlyTheResolverReadsKeys keeps Key private to the credential resolver
// in practice: any other package must go through internal/platform/credentials so
// user overrides apply (MET-085) and keys stay in one place.
func TestOnlyTheResolverReadsKeys(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	allowed := map[string]bool{filepath.Join("internal", "platform", "credentials"): true, filepath.Join("internal", "platform", "projectkeys"): true}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			switch entry.Name() {
			case "node_modules", "submodules", ".git", "spike":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || allowed[filepath.Dir(rel)] {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		name := ""
		for _, spec := range file.Imports {
			if strings.Trim(spec.Path.Value, `"`) == "github.com/gpdl49/bonnyread/internal/platform/projectkeys" {
				name = "projectkeys"
				if spec.Name != nil {
					name = spec.Name.Name
				}
			}
		}
		if name == "" {
			return nil
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "Key" {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == name {
					t.Errorf("%s reads a project key; use internal/platform/credentials", rel)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestBuildLdflagsInjectsKeys builds a probe with scripts/build-ldflags so a
// wrong -X path, which the linker ignores silently, fails here.
func TestBuildLdflagsInjectsKeys(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	flags := func(env ...string) string {
		command := exec.Command("sh", filepath.Join(root, "scripts", "build-ldflags"))
		command.Env = append(withoutKeys(os.Environ()), env...)
		output, err := command.Output()
		if err != nil {
			t.Fatalf("build-ldflags failed: %v", err)
		}
		return strings.TrimSpace(string(output))
	}
	if got := flags(); got != "" {
		t.Fatal("build-ldflags printed flags without key variables")
	}
	if got := flags("BONNYREAD_TVDB_API_KEY="); got != "" {
		t.Fatal("build-ldflags printed a flag for an empty variable")
	}
	command := exec.Command("sh", filepath.Join(root, "scripts", "build-ldflags"))
	command.Env = append(withoutKeys(os.Environ()), "BONNYREAD_TVDB_API_KEY=not a key")
	if output, err := command.CombinedOutput(); err == nil || strings.Contains(string(output), "not a key") {
		t.Fatal("build-ldflags must reject unsafe characters without echoing the value")
	}

	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{name: "normal", want: "tvdb=false\ntmdb=false\n"},
		{
			name: "release",
			env:  []string{"BONNYREAD_REQUIRE_PROJECT_KEYS=1", "BONNYREAD_TVDB_API_KEY=synthetic-tvdb-key", "BONNYREAD_TMDB_API_KEY=synthetic-tmdb-key"},
			want: "tvdb=true\ntmdb=true\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), "probe")
			build := exec.Command("go", "build", "-ldflags", flags(tc.env...), "-o", binary, "./internal/platform/projectkeys/testdata/probe")
			build.Dir = root
			build.Env = withoutKeys(os.Environ())
			if output, err := build.CombinedOutput(); err != nil {
				t.Fatalf("probe build failed: %v\n%s", err, output)
			}
			output, err := exec.Command(binary).Output()
			if err != nil {
				t.Fatal(err)
			}
			if got := string(output); got != tc.want {
				t.Fatalf("probe reported %q", got)
			}
		})
	}
}

func TestBuildLdflagsRequiresBothReleaseKeys(t *testing.T) {
	for _, tc := range []struct {
		missing string
		present string
	}{
		{missing: "BONNYREAD_TVDB_API_KEY", present: "BONNYREAD_TMDB_API_KEY"},
		{missing: "BONNYREAD_TMDB_API_KEY", present: "BONNYREAD_TVDB_API_KEY"},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			command := exec.Command("sh", "../../../scripts/build-ldflags")
			command.Env = append(withoutKeys(os.Environ()), "BONNYREAD_REQUIRE_PROJECT_KEYS=1", tc.present+"=synthetic-key", tc.missing+"=")
			output, err := command.CombinedOutput()
			want := "build-ldflags: " + tc.missing + " is required for a release build\n"
			if err == nil || string(output) != want {
				t.Fatal("expected a release build to fail and name only the missing variable")
			}
		})
	}
}

func withoutKeys(env []string) []string {
	kept := env[:0:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, "BONNYREAD_TVDB_API_KEY=") &&
			!strings.HasPrefix(entry, "BONNYREAD_TMDB_API_KEY=") &&
			!strings.HasPrefix(entry, "BONNYREAD_REQUIRE_PROJECT_KEYS=") {
			kept = append(kept, entry)
		}
	}
	return kept
}
