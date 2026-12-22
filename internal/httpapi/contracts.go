package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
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
// includes them. cmd/bonnyread uses New.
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
		if err := mergeNamed(live, draft, "paths", ""); err != nil {
			return nil, err
		}
		components, _ := draft["components"].(map[string]any)
		for kind := range components {
			if err := mergeNamed(live["components"].(map[string]any), components, kind, "#/components/"+kind+"/"); err != nil {
				return nil, err
			}
		}
	}
	if raw, err = json.Marshal(live); err != nil {
		return nil, err
	}
	return openapi3.NewLoader().LoadFromData(raw)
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
