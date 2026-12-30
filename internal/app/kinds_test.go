package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
)

func TestMediaAPIKindInterfaces(t *testing.T) {
	for _, entry := range []struct {
		name        string
		constructor reflect.Type
		argument    int
	}{
		{"movie catalogue", reflect.TypeOf(httpapi.NewMovieAPI), 1},
		{"movie search", reflect.TypeOf(httpapi.NewMovieAPI), 2},
		{"TV catalogue", reflect.TypeOf(httpapi.NewTVAPI), 0},
		{"TV search", reflect.TypeOf(httpapi.NewTVAPI), 1},
		{"TV adoption", reflect.TypeOf(httpapi.ConfirmTVLibraryImport), 1},
	} {
		t.Run(entry.name, func(t *testing.T) {
			port := entry.constructor.In(entry.argument)
			if port.Kind() == reflect.Func && port.NumOut() == 1 {
				port = port.Out(0)
			}
			if port.Kind() != reflect.Interface || port.NumMethod() == 0 {
				t.Fatalf("kind must reach the API through a typed interface, got %s", port)
			}
		})
	}
}

func TestKindCompositionBuildTag(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	appDir := filepath.Join(root, "internal", "app")
	composition := filepath.Join(appDir, "registration.go")
	source, err := os.ReadFile(composition)
	if err != nil {
		t.Fatal(err)
	}
	// Add a fixture to the production module list for this build only.
	const list = "return []registry.Module{"
	if strings.Count(string(source), list) != 1 {
		t.Fatal("could not locate the production module list")
	}
	instrumented := strings.Replace(string(source), list, "modules := []registry.Module{", 1)
	i := strings.LastIndex(instrumented, "\n}")
	instrumented = instrumented[:i] + "\n\treturn append(modules, fixtureModules()...)" + instrumented[i:]

	fixtures := map[string]string{
		"registration.go": instrumented,
		"kind_fixture_include.go": `//go:build !exclude_kind_fixture
package app
import (
	"github.com/gpdl49/bonnyread/internal/kinds/testdata/compositionfixture"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
)
func fixtureModules() []registry.Module { return []registry.Module{&compositionfixture.Module{}} }
`,
		"kind_fixture_exclude.go": `//go:build exclude_kind_fixture
package app
import "github.com/gpdl49/bonnyread/internal/platform/registry"
func fixtureModules() []registry.Module { return nil }
`,
	}
	replace := make(map[string]string, len(fixtures))
	for name, fixture := range fixtures {
		file := filepath.Join(work, name)
		if err := os.WriteFile(file, []byte(fixture), 0600); err != nil {
			t.Fatal(err)
		}
		replace[filepath.Join(appDir, name)] = file
	}
	overlayData, err := json.Marshal(struct{ Replace map[string]string }{replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(overlay, overlayData, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tags string
		linked     bool
	}{
		{"included", "", true},
		{"excluded", "exclude_kind_fixture", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary := filepath.Join(work, tc.name)
			cmd := exec.CommandContext(t.Context(), "go", "build", "-p", "4", "-overlay", overlay, "-tags", tc.tags, "-o", binary, "./cmd/bonnyread")
			cmd.Dir = root
			cmd.Env = append(cmd.Environ(), "GOFLAGS=", "GOWORK=off")
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build %s: %v\n%s", tc.name, err, output)
			}
			cmd = exec.CommandContext(t.Context(), "go", "tool", "nm", binary)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if linked := strings.Contains(string(out), repositoryImportPath+"internal/kinds/testdata/compositionfixture."); linked != tc.linked {
				t.Errorf("fixture linked = %t, want %t", linked, tc.linked)
			}
			for _, name := range []string{"movie", "tv"} {
				if !strings.Contains(string(out), repositoryImportPath+"internal/kinds/"+name+".") {
					t.Errorf("production kind %s missing from binary", name)
				}
			}
		})
	}
}
