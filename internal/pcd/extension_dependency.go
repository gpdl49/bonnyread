package pcd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Adding the extension schema dependency to an existing database
// (07-profiles PRF-068).

// ErrExtensionDeclared reports a manifest that already depends on the
// extension schema.
var ErrExtensionDeclared = errors.New("the manifest already declares the extension schema")

// CheckExtensionSpec reports whether spec is a version or caret range of the
// extension schema major bonnyread reads.
func CheckExtensionSpec(spec string) error {
	r, ok := parseRange(spec)
	if !ok || r.min[0] != SupportedExtensionMajor {
		return fmt.Errorf("%w: extension schema version %q is not a version or caret range of major %d",
			ErrIncompatible, spec, SupportedExtensionMajor)
	}
	return nil
}

// AddExtensionDependency rewrites pcd.json to also depend on the extension
// schema at url and spec, keeping every other key (re-encoded, keys sorted).
// The result passes Check.
func AddExtensionDependency(content []byte, url, spec string) ([]byte, error) {
	manifest, err := ParseManifest(content)
	if err != nil {
		return nil, err
	}
	for declared := range manifest.Dependencies {
		if c := CanonicalRepoURL(declared); c == ExtensionSchemaURL || extensionURLAliases[c] {
			return nil, ErrExtensionDeclared
		}
	}
	var doc, dependencies map[string]json.RawMessage
	if err := json.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("%w: pcd.json: %v", ErrIncompatible, err)
	}
	if raw, ok := doc["dependencies"]; ok {
		if err := json.Unmarshal(raw, &dependencies); err != nil {
			return nil, fmt.Errorf("%w: pcd.json dependencies: %v", ErrIncompatible, err)
		}
	}
	if dependencies == nil {
		dependencies = map[string]json.RawMessage{}
	}
	if dependencies[url], err = json.Marshal(spec); err != nil {
		return nil, err
	}
	if doc["dependencies"], err = json.Marshal(dependencies); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(doc); err != nil {
		return nil, err
	}
	rewritten, err := ParseManifest(out.Bytes())
	if err != nil {
		return nil, err
	}
	if _, extension, err := rewritten.Check(); err != nil {
		return nil, err
	} else if extension == nil {
		return nil, fmt.Errorf("%w: the extension schema dependency was not added", ErrIncompatible)
	}
	return out.Bytes(), nil
}
