package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"

	"github.com/gpdl49/bonnyread/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

const maxBody = 16 << 10

type server struct {
	backend       Backend
	notifications NotificationBackend
	origin        string
	secure        bool
	loopback      bool
	streams       streamLimiter
	poll          time.Duration
	heartbeat     time.Duration
}

type contextKey uint8

const (
	requestInfoKey contextKey = iota
	mountPathKey
)

// AtMount records the validated mount path before it is stripped by the root
// router so response locations and path-scoped cookies retain the public scope.
func AtMount(handler http.Handler, base string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), mountPathKey, base)
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

func mountPath(ctx context.Context) string {
	base, _ := ctx.Value(mountPathKey).(string)
	return base
}

type requestInfo struct {
	operation string
	hash      string
	token     string
	peer      string
	userAgent string
	principal access.Principal
	// tls is set when the request arrived over TLS; cookies set in reply
	// are then Secure even when the public origin is http (DEP-003).
	tls bool
}

// secureCookies reports whether cookies set for this request are Secure.
func (s *server) secureCookies(ctx context.Context) bool {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	return s.secure || info.tls
}

// New serves the first-live API at the paths in the OpenAPI contract.
// It does not register the routes of the operations that httpapi does not
// implement itself (see NewWithOperations).
func New(backend Backend, publicOrigin string) (http.Handler, error) {
	return newHandler(backend, publicOrigin, 500*time.Millisecond, 15*time.Second, nil)
}

// newHandler serves the contract. The routes of the operations that the server
// does not implement are registered only with ops, which serves them.
func newHandler(backend Backend, publicOrigin string, poll, heartbeat time.Duration, ops *operationOverrides) (http.Handler, error) {
	// The published bundle, unlike the generated embedded spec, keeps component
	// aliases ($ref) as written.
	spec, err := openapi3.NewLoader().LoadFromData(api.OpenAPI)
	if err != nil {
		return nil, fmt.Errorf("httpapi: load OpenAPI: %w", err)
	}
	if backend == nil {
		return nil, errors.New("httpapi: backend is required")
	}
	origin, err := canonicalOrigin(publicOrigin)
	if err != nil {
		return nil, fmt.Errorf("httpapi: public origin: %w", err)
	}
	if err := spec.Validate(context.Background()); err != nil {
		return nil, fmt.Errorf("httpapi: validate OpenAPI: %w", err)
	}
	document, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("httpapi: encode OpenAPI: %w", err)
	}
	u, _ := url.Parse(origin) // canonicalOrigin already validated the URL.
	host := u.Hostname()
	ip, _ := netip.ParseAddr(host)
	s := &server{
		backend: backend, origin: origin, secure: u.Scheme == "https",
		loopback: host == "localhost" || ip.Unmap().IsLoopback(),
		poll:     poll, heartbeat: heartbeat,
	}
	mux := &contractMux{ServeMux: http.NewServeMux(), server: s, spec: spec, others: ops != nil}
	var operations gen.StrictServerInterface = firstLiveOperations{server: s}
	if ops != nil {
		s.notifications = ops.notifications
		operations = ops.compose(LiveOperations{s})
	}
	strict := gen.NewStrictHandlerWithOptions(operations, nil, gen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: bindingError,
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			writeError(w, r.Context(), err)
		},
	})
	generated := gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{BaseRouter: mux, ErrorHandlerFunc: bindingError})
	if mux.err != nil {
		return nil, mux.err
	}
	mux.ServeMux.HandleFunc("GET /api/v1/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		principal, _, err := s.authenticate(r)
		if err == nil {
			err = s.authorize(r.Context(), "getOpenAPIDocument", "authenticated", nil, principal)
		}
		if err != nil {
			writeError(w, r.Context(), err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(document)
	})
	return s.guard(generated, mux.ServeMux), nil
}

// The mux supplies the matched path values to kin before generated binding.
type contractMux struct {
	*http.ServeMux
	*server
	spec *openapi3.T
	// others registers the routes of the operations that the server does not
	// implement itself.
	others bool
	err    error
}

func (m *contractMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	method, path, _ := strings.Cut(pattern, " ")
	item := m.spec.Paths.Value(path)
	if item == nil || item.GetOperation(method) == nil {
		m.err = fmt.Errorf("httpapi: generated route %q missing from OpenAPI", pattern)
		return
	}
	if !m.others && !servesOperationID(item.GetOperation(method).OperationID) {
		return
	}
	route := &routers.Route{Spec: m.spec, Path: path, PathItem: item, Method: method, Operation: item.GetOperation(method)}
	if _, err := operationPermission(route.Operation); err != nil {
		m.err = errors.Join(m.err, err)
		return
	}
	m.ServeMux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		m.validate(w, r, route, handler)
	})
}

func (s *server) validate(w http.ResponseWriter, r *http.Request, route *routers.Route, next http.HandlerFunc) {
	raw := w
	recorder := &statusRecorder{ResponseWriter: w}
	defer observe(recorder, r, route, time.Now())
	w = s.sessionCookieResponse(recorder, r, route.Operation.OperationID)
	if telemetry.Enabled() {
		ctx, span := startRequestSpan(r, route)
		r = r.WithContext(ctx)
		defer finishRequestSpan(span, recorder)
	}
	if r.Method != route.Method {
		w.Header().Set("Allow", route.Method)
		writeError(w, r.Context(), &Problem{Status: 405, Code: "validation_failed", Detail: "Method is not allowed."})
		return
	}
	ctx := r.Context()
	_, policy := s.forwardAuth()
	info := requestInfo{operation: route.Operation.OperationID, peer: clientIP(r, policy.TrustedProxies), userAgent: r.UserAgent(), tls: r.TLS != nil}
	var authErr error
	authenticated := false
	input := &openapi3filter.RequestValidationInput{
		Request:    r,
		Route:      route,
		PathParams: make(map[string]string),
		Options: &openapi3filter.Options{
			AuthenticationFunc: func(_ context.Context, check *openapi3filter.AuthenticationInput) error {
				switch check.SecuritySchemeName {
				case "session", "plainSession", "bearer", "apiKey":
					// Every scheme resolves the same credential once.
					if !authenticated {
						authenticated = true
						info.principal, info.token, authErr = s.authenticate(r)
					}
				default:
					authErr = errors.New("unknown OpenAPI security scheme")
				}
				return authErr
			},
		},
	}
	for _, params := range []openapi3.Parameters{route.PathItem.Parameters, route.Operation.Parameters} {
		for _, ref := range params {
			if ref.Value.In == openapi3.ParameterInPath {
				input.PathParams[ref.Value.Name] = r.PathValue(ref.Value.Name)
			}
		}
	}
	for _, header := range []string{"Idempotency-Key", "Last-Event-ID", "Content-Type"} {
		if len(r.Header.Values(header)) > 1 {
			writeValidation(w, ctx, "/headers/"+header, "Send a single header value.")
			return
		}
	}
	streamType := streamRequestType(route.Operation)
	if streamType != "" {
		prepareStreamValidation(input, r)
	}
	var body []byte
	if streamType == "" && r.Body != nil && r.Body != http.NoBody {
		defer r.Body.Close()
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(raw, r.Body, maxBody))
		if err != nil {
			writeRequestValidation(w, ctx, err)
			return
		}
		if len(body) > 0 && route.Operation.RequestBody == nil {
			writeValidation(w, ctx, "", "This operation does not accept a request body.")
			return
		}
		if len(body) > 0 && !json.Valid(body) {
			writeValidation(w, ctx, "", "Expected a single JSON value.")
			return
		}
		r.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
		r.Body, _ = r.GetBody()
	}
	if err := openapi3filter.ValidateRequest(ctx, input); err != nil {
		if authErr != nil {
			writeError(w, ctx, authErr)
		} else {
			writeRequestValidation(w, ctx, err)
		}
		return
	}
	ctx = logging.WithUserID(ctx, info.principal.UserID)
	slog.DebugContext(ctx, "HTTP API request", "operation", info.operation, "method", r.Method)
	if permission, _ := route.Operation.Extensions["x-permission"].(string); permission != "public" {
		if !info.principal.Authenticated() {
			writeError(w, ctx, &Problem{Status: 401, Code: "unauthenticated", Detail: "A valid session or API key is required."})
			return
		}
		if err := s.authorize(context.WithValue(ctx, requestInfoKey, info), route.Operation.OperationID, permission, route.Operation.Extensions, info.principal); err != nil {
			writeError(w, ctx, err)
			return
		}
	}
	if streamType != "" {
		if !validateStreamRequest(w, r, streamType) {
			return
		}
		ctx = context.WithValue(ctx, streamLengthKey{}, r.ContentLength)
	}
	if route.Operation.Parameters.GetByInAndName(openapi3.ParameterInHeader, "Idempotency-Key") != nil && r.Header.Get("Idempotency-Key") != "" {
		var err error
		info.hash, err = hashRequest(r, route, body)
		if err != nil {
			writeRequestValidation(w, ctx, err)
			return
		}
	}
	next(w, r.WithContext(context.WithValue(ctx, requestInfoKey, info)))
}

func hashRequest(r *http.Request, route *routers.Route, rawBody []byte) (string, error) {
	segments := strings.Split(route.Path, "/")
	for i, segment := range segments {
		if name, ok := strings.CutPrefix(segment, "{"); ok {
			segments[i] = url.PathEscape(r.PathValue(strings.TrimSuffix(name, "}")))
		}
	}
	var body any
	if len(rawBody) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(rawBody))
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			return "", err
		}
	}
	var input bytes.Buffer
	if err := json.NewEncoder(&input).Encode([]any{route.Operation.OperationID, r.Method, strings.Join(segments, "/"), body}); err != nil {
		return "", err
	}
	sum := sha256.Sum256(input.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func bindingError(w http.ResponseWriter, r *http.Request, _ error) {
	writeValidation(w, r.Context(), "", "Request parameters or body are invalid.")
}

func writeRequestValidation(w http.ResponseWriter, ctx context.Context, err error) {
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		writeProblem(w, ctx, Problem{Status: 413, Code: "validation_failed", Detail: "The request body is too large."}, nil)
		return
	}
	var reqErr *openapi3filter.RequestError
	var schemaErr *openapi3.SchemaError
	pointer := ""
	switch {
	case errors.As(err, &reqErr) && reqErr.Parameter != nil:
		pointer = "/" + reqErr.Parameter.In + "/" + escapePointer(reqErr.Parameter.Name)
	case errors.As(err, &schemaErr):
		for _, part := range schemaErr.JSONPointer() {
			pointer += "/" + escapePointer(part)
		}
	}
	writeValidation(w, ctx, pointer, "Request parameters or body do not match the API contract.")
}

func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// FieldError is one entry of a problem's errors list.
type FieldError = fieldError

type fieldError = struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Pointer string `json:"pointer"`
}

func writeValidation(w http.ResponseWriter, ctx context.Context, pointer, detail string) {
	fields := []fieldError{{Pointer: pointer, Code: "validation_failed", Message: detail}}
	writeProblem(w, ctx, Problem{Status: 400, Code: "validation_failed", Detail: detail}, &fields)
}

func writeError(w http.ResponseWriter, ctx context.Context, err error) {
	err = IdentityProblem(err)
	var throttled *throttledError
	if errors.As(err, &throttled) {
		_ = loginThrottled{ctx: ctx, retry: throttled.retry}.VisitLoginResponse(w)
		return
	}
	var problem *Problem
	if errors.As(AccessProblem(err), &problem) && problem != nil && problem.Status >= 400 && problem.Status <= 599 && gen.ProblemCode(problem.Code).Valid() {
		var fields *[]fieldError
		if len(problem.Errors) > 0 {
			fields = &problem.Errors
		}
		var extended ExtendedProblem
		if errors.As(err, &extended) {
			id := logging.RequestID(ctx)
			writeProblemHeader(w, ctx, *problem)
			_ = json.NewEncoder(w).Encode(extended.ProblemBody(id))
			return
		}
		writeProblem(w, ctx, *problem, fields)
		return
	}
	// The client sees only internal_error; the cause goes to the log.
	slog.ErrorContext(ctx, "HTTP API internal error", "error", err)
	writeProblem(w, ctx, Problem{Status: 500, Code: "internal_error", Detail: "The request could not be completed."}, nil)
}

func writeProblemHeader(w http.ResponseWriter, ctx context.Context, problem Problem) {
	slog.DebugContext(ctx, "HTTP API problem", "status", problem.Status, "code", problem.Code)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(problem.Status)
}

func writeProblem(w http.ResponseWriter, ctx context.Context, problem Problem, fields *[]fieldError) {
	id := logging.RequestID(ctx)
	writeProblemHeader(w, ctx, problem)
	body := gen.Problem{
		Type:  "https://bonnyread.dev/problems/" + problem.Code,
		Title: http.StatusText(problem.Status), Status: problem.Status, Detail: problem.Detail,
		Instance: id, Code: gen.ProblemCode(problem.Code), Errors: fields,
	}
	if len(problem.Issues) > 0 {
		body.Issues = &problem.Issues
	}
	if len(problem.Fields) > 0 {
		body.Fields = &problem.Fields
	}
	if len(problem.Candidates) > 0 {
		body.Candidates = &problem.Candidates
	}
	_ = json.NewEncoder(w).Encode(body)
}
