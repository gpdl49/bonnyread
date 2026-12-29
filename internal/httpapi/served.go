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

// LiveOperations exposes the methods implemented by the first-live API for
// embedding in a server that also implements the remaining operations.
type LiveOperations struct{ *server }

// NewWithOperations serves the full contract. compose combines the first-live
// handlers with the remaining operations before the routes are bound.
func NewWithOperations(backend Backend, publicOrigin string, notifications NotificationBackend, compose func(LiveOperations) gen.StrictServerInterface) (http.Handler, error) {
	if compose == nil {
		return nil, errors.New("httpapi: operations are required")
	}
	ops := &operationOverrides{compose: compose, notifications: notifications}
	return newHandler(backend, publicOrigin, 500*time.Millisecond, 15*time.Second, ops)
}

type operationOverrides struct {
	compose       func(LiveOperations) gen.StrictServerInterface
	notifications NotificationBackend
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

// firstLiveOperations satisfies the bindings for the subset served by New.
// The mux does not register routes for the embedded interface's methods.
type firstLiveOperations struct {
	*server
	unregisteredOperations
}

type unregisteredOperations struct{ gen.StrictServerInterface }

// WriteError writes err as a problem document. Bindings use it for errors that
// also carry headers.
func WriteError(w http.ResponseWriter, ctx context.Context, err error) { writeError(w, ctx, err) }

// MountPath is the public path prefix of a request, for Location headers.
func MountPath(ctx context.Context) string { return mountPath(ctx) }

var _ gen.StrictServerInterface = firstLiveOperations{}
