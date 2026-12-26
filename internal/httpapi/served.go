package httpapi

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// Served stands in for the operations that httpapi implements itself. A type
// that implements the other operations of the contract (internal/requestapi)
// embeds it to satisfy gen.StrictServerInterface; its methods are never called.
type Served struct{ gen.StrictServerInterface }

// NewWithOperations is New with the operations of the contract that httpapi
// does not implement itself: ops serves them, with the same validation,
// credentials, origin check, authorization, metrics and problem documents as
// the rest. cmd/bonnyread serves the request operations this way
// (internal/requestapi).
func NewWithOperations(backend Backend, publicOrigin string, ops gen.StrictServerInterface) (http.Handler, error) {
	if ops == nil {
		return nil, errors.New("httpapi: operations are required")
	}
	return newHandler(backend, publicOrigin, 500*time.Millisecond, 15*time.Second, ops)
}

// ServesOperation reports whether httpapi implements the operation with the
// given generated method name itself. The others need NewWithOperations.
func ServesOperation(name string) bool {
	_, ok := reflect.TypeFor[*server]().MethodByName(name)
	return ok
}

// servesOperationID is ServesOperation for an OpenAPI operationId.
func servesOperationID(id string) bool {
	return id != "" && ServesOperation(strings.ToUpper(id[:1])+id[1:])
}

// operations is every operation: the server's own and, one level deeper, the
// others, so that the server's methods take precedence.
type operations struct {
	*server
	others
}

type others struct{ gen.StrictServerInterface }

// WriteError writes err as a problem document. Bindings use it for errors that
// also carry headers.
func WriteError(w http.ResponseWriter, ctx context.Context, err error) { writeError(w, ctx, err) }

// MountPath is the public path prefix of a request, for Location headers.
func MountPath(ctx context.Context) string { return mountPath(ctx) }

var _ gen.StrictServerInterface = operations{}
