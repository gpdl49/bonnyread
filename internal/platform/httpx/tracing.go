package httpx

import (
	"net/http"
	"net/url"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

func (c *Client) traceAttempt(req *http.Request) (resp *http.Response, err error) {
	method := req.Method
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
	default:
		method = "_OTHER"
	}
	ctx, span := telemetry.Start(req.Context(), method, trace.WithSpanKind(trace.SpanKindClient))
	defer func() { telemetry.End(span, err) }()
	if span.IsRecording() {
		span.SetAttributes(
			attribute.String("http.request.method", method),
			attribute.String("url.full", redactedTraceURL(req)),
			attribute.String("bonnyread.target_type", c.policy.Purpose),
		)
	}
	req = req.WithContext(ctx)
	if c.traceOrigin != nil && sameOrigin(req.URL, c.traceOrigin) &&
		(req.Host == "" || strings.EqualFold(req.Host, req.URL.Host)) {
		telemetry.InjectParent(ctx, req.Header)
	}
	resp, err = c.client.Do(req)
	if resp != nil {
		span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
		if resp.StatusCode >= 400 {
			span.SetStatus(codes.Error, "")
		}
	}
	return resp, err
}

func redactedTraceURL(req *http.Request) string {
	// Paths, queries and fragments can all carry credentials, including keys
	// in download URLs. Keep the origin and scrub known request credentials.
	origin := url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host}
	secrets := []string{req.Header.Get("X-API-Key")}
	for name, values := range req.URL.Query() {
		switch strings.ToLower(name) {
		case "apikey", "api_key", "access_token", "token", "key", "password":
			secrets = append(secrets, values...)
		}
	}
	return Redactor(secrets...)(origin.String())
}
