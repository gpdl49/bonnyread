package stagedcontract

import (
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// The bindings are generated from the committed join: each operation in it
// has exactly one server method, and none is in the published contract.
func TestBindingsMatchTheJoinedContract(t *testing.T) {
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = true
	doc, err := loader.LoadFromDataWithPath(openapi.Staged, mustURL(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	live, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	var operations []string
	for path, item := range doc.Paths.Map() {
		if live.Paths.Value(path) != nil {
			t.Errorf("%s is already published", path)
		}
		for _, op := range item.Operations() {
			operations = append(operations, strings.ToUpper(op.OperationID[:1])+op.OperationID[1:])
		}
	}
	server := reflect.TypeFor[StrictServerInterface]()
	var methods []string
	for i := range server.NumMethod() {
		methods = append(methods, server.Method(i).Name)
	}
	slices.Sort(operations)
	slices.Sort(methods)
	if !slices.Equal(operations, methods) {
		t.Fatalf("stale bindings: operations %v, methods %v; run go generate ./internal/httpapi/stagedcontract/...", operations, methods)
	}
}

func mustURL(t *testing.T) *url.URL {
	t.Helper()
	u, err := url.Parse("../../../api/openapi/p1-staged.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return u
}
