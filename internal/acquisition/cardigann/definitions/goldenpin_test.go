package definitions

import (
	"encoding/json"
	"os"
	"testing"
)

// TestGoldenSuitePin keeps the golden suite's committed expected-failures
// list on the same revision as DefaultPin. The CI job (check.yaml, job
// cardigann-golden) fetches the commit named in that file, so moving the pin
// without regenerating the list would otherwise test the old revision.
func TestGoldenSuitePin(t *testing.T) {
	data, err := os.ReadFile("../testdata/prowlarr/expected-failures.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected struct{ Commit, Tree string }
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	if expected.Commit != DefaultPin.Commit || expected.Tree != DefaultPin.Tree {
		t.Fatalf("expected-failures pin %s/%s, DefaultPin %s/%s: regenerate with v11inventory -suite -write-expected",
			expected.Commit, expected.Tree, DefaultPin.Commit, DefaultPin.Tree)
	}
}
