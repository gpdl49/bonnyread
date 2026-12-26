package pcd

import (
	"errors"
	"strings"
	"testing"
)

func TestAddExtensionDependency(t *testing.T) {
	in := `{"name":"Synthetic <x> & y","version":"2.3.4","custom":{"n":9007199254740993},` +
		`"dependencies":{"https://github.com/Dictionarry-Hub/schema":"^1.1.0"},"profilarr":{"minimum_version":"2.0.0"}}`
	out, err := AddExtensionDependency([]byte(in), ExtensionSchemaURL, "^0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"Synthetic <x> & y"`, `"version": "2.3.4"`, `9007199254740993`,
		`"https://github.com/Dictionarry-Hub/schema": "^1.1.0"`, `"` + ExtensionSchemaURL + `": "^0.1.0"`, `"minimum_version": "2.0.0"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if _, err := AddExtensionDependency(out, ExtensionSchemaURL, "^0.1.0"); !errors.Is(err, ErrExtensionDeclared) {
		t.Errorf("second add = %v", err)
	}
	for name, content := range map[string]string{
		"not JSON":           `{`,
		"no schema":          `{"name":"x"}`,
		"unknown dependency": `{"name":"x","dependencies":{"https://example.test/other":"1.0.0"}}`,
	} {
		if _, err := AddExtensionDependency([]byte(content), ExtensionSchemaURL, "^0.1.0"); !errors.Is(err, ErrIncompatible) {
			t.Errorf("%s = %v", name, err)
		}
	}
	for spec, ok := range map[string]bool{"^0.1.0": true, "0.1.0": true, "^1.0.0": false, "latest": false, "": false} {
		if err := CheckExtensionSpec(spec); (err == nil) != ok {
			t.Errorf("CheckExtensionSpec(%q) = %v", spec, err)
		}
	}
}
