package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"gopkg.in/yaml.v3"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// Contract is an OpenAPI document that extends the first-live one, with the
// generated bindings of its operations. The document is YAML and refers to
// shared components as first-live.yaml#/components/….
type Contract struct {
	Document []byte
	Register func(Bindings)
}

// Bindings is what generated bindings need so that their operations get the
// same validation, credentials, origin check, authorization, metrics and
// problem documents as the first-live ones.
type Bindings struct {
	Router interface {
		HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
		ServeHTTP(http.ResponseWriter, *http.Request)
	}
	RequestError  func(http.ResponseWriter, *http.Request, error)
	ResponseError func(http.ResponseWriter, *http.Request, error)
}

// NewWithContracts is New with further contracts. The served OpenAPI document
// includes their paths, webhooks and components. cmd/bonnyread serves the
// request contract this way (internal/requestapi).
func NewWithContracts(backend Backend, publicOrigin string, contracts ...Contract) (http.Handler, error) {
	spec, err := extendSpec(contracts)
	if err != nil {
		return nil, fmt.Errorf("httpapi: extend OpenAPI: %w", err)
	}
	return newContractHandler(backend, publicOrigin, spec, 500*time.Millisecond, 15*time.Second, func(mux *contractMux) {
		for _, contract := range contracts {
			contract.Register(Bindings{Router: mux, RequestError: bindingError,
				ResponseError: func(w http.ResponseWriter, r *http.Request, err error) { writeError(w, r.Context(), err) }})
		}
	})
}

// extendSpec merges the contracts into the first-live document. Two documents
// that define one path or component differently cannot be published together,
// so that is an error.
func extendSpec(contracts []Contract) (*openapi3.T, error) {
	raw, err := gen.GetSpecJSON()
	if err != nil {
		return nil, err
	}
	var live map[string]any
	if err := json.Unmarshal(raw, &live); err != nil {
		return nil, err
	}
	for _, contract := range contracts {
		var source any
		if err := yaml.Unmarshal(contract.Document, &source); err != nil {
			return nil, err
		}
		if raw, err = json.Marshal(source); err != nil {
			return nil, err
		}
		var draft map[string]any
		if err := json.Unmarshal(bytes.ReplaceAll(raw, []byte(`"first-live.yaml#/`), []byte(`"#/`)), &draft); err != nil {
			return nil, err
		}
		// Operations inherit these from the document that they end up in.
		if draft["openapi"] != live["openapi"] || !reflect.DeepEqual(draft["security"], live["security"]) {
			return nil, fmt.Errorf("a contract has another OpenAPI version or default security")
		}
		for _, key := range []string{"paths", "webhooks"} {
			if err := mergeNamed(live, draft, key, ""); err != nil {
				return nil, err
			}
		}
		components, _ := draft["components"].(map[string]any)
		for kind := range components {
			if err := mergeNamed(live["components"].(map[string]any), components, kind, "#/components/"+kind+"/"); err != nil {
				return nil, err
			}
		}
		if err := extendEnums(live, draft[enumExtensions]); err != nil {
			return nil, err
		}
	}
	if raw, err = json.Marshal(live); err != nil {
		return nil, err
	}
	return openapi3.NewLoader().LoadFromData(raw)
}

// enumExtensions is the top-level key with which a contract adds values to a
// published enum: a map from a #/components/… pointer to a list of
// {value, varname}. The varname keeps x-enum-varnames aligned with enum.
const enumExtensions = "x-enum-extensions"

// extendEnums adds the values of each extension to the enum at its pointer. A
// pointer that is not an enum, or a value that is already there, is an error.
func extendEnums(live map[string]any, extensions any) error {
	if extensions == nil {
		return nil
	}
	byPointer, ok := extensions.(map[string]any)
	if !ok {
		return fmt.Errorf("%s is not a map", enumExtensions)
	}
	for pointer, added := range byPointer {
		target, ok := resolvePointer(live, pointer)
		enum, isEnum := target["enum"].([]any)
		if !ok || !isEnum {
			return fmt.Errorf("%s: %q is not a published enum", enumExtensions, pointer)
		}
		names, hasNames := target["x-enum-varnames"].([]any)
		values, ok := added.([]any)
		if !ok || len(values) == 0 {
			return fmt.Errorf("%s: %q adds no values", enumExtensions, pointer)
		}
		for _, raw := range values {
			entry, _ := raw.(map[string]any)
			value, _ := entry["value"].(string)
			name, _ := entry["varname"].(string)
			if value == "" || name == "" || len(entry) != 2 {
				return fmt.Errorf("%s: %q needs exactly a value and a varname", enumExtensions, pointer)
			}
			if slices.Contains(enum, any(value)) {
				return fmt.Errorf("%s: %q already lists %q", enumExtensions, pointer, value)
			}
			enum = append(enum, value)
			names = append(names, name)
		}
		target["enum"] = enum
		if hasNames {
			target["x-enum-varnames"] = names
		}
	}
	return nil
}

func resolvePointer(document map[string]any, pointer string) (map[string]any, bool) {
	path, ok := strings.CutPrefix(pointer, "#/components/")
	if !ok {
		return nil, false
	}
	node := document["components"]
	for _, part := range strings.Split(path, "/") {
		parent, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		node = parent[strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")]
	}
	target, ok := node.(map[string]any)
	return target, ok
}

// mergeNamed adds the members of from[key] to into[key]. A member that only
// refers to the published one of the same name (at prefix) is already there.
func mergeNamed(into, from map[string]any, key, prefix string) error {
	added, _ := from[key].(map[string]any)
	existing, ok := into[key].(map[string]any)
	if !ok {
		existing = make(map[string]any)
		into[key] = existing
	}
	for name, value := range added {
		if _, taken := existing[name]; !taken {
			existing[name] = value
		} else if prefix == "" || !reflect.DeepEqual(value, map[string]any{"$ref": prefix + name}) {
			return fmt.Errorf("%s %q is already published", key, name)
		}
	}
	return nil
}

// WriteError writes err as a problem document. Bindings use it for errors that
// also carry headers.
func WriteError(w http.ResponseWriter, ctx context.Context, err error) { writeError(w, ctx, err) }

// MountPath is the public path prefix of a request, for Location headers.
func MountPath(ctx context.Context) string { return mountPath(ctx) }
