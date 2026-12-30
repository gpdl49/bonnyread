package egress

import "github.com/gpdl49/bonnyread/internal/platform/httpx"

// NewTrackerHTTP creates the HTTP client for a tracker with a resolved route.
// A nil proxy connects directly, as required by D43.
func NewTrackerHTTP(policy httpx.Policy) (*httpx.Client, error) {
	policy.EnvironmentProxy = false
	return httpx.New(policy)
}

// NewTrackerHTTPWithDefault resolves the default tracker route for a
// long-lived client. An unset or deselected default means a direct route.
func NewTrackerHTTPWithDefault(policy httpx.Policy, resolve httpx.ProxyResolver) (*httpx.EgressClient, error) {
	policy.EnvironmentProxy = false
	return httpx.NewWithEgress(policy, resolve)
}
