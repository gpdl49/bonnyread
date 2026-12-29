package contracttest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

var projection = Projection{Engine: arr.Engine{}}

const fixtureDirectory = "../../../../testdata/release-parser"

func loadFixture[T any](t *testing.T, name string, load func(*os.File) (T, error)) T {
	t.Helper()
	path := filepath.Join(fixtureDirectory, name)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	value, err := load(file)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return value
}
