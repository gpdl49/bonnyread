package egress

import "github.com/gpdl49/bonnyread/internal/platform/httpx"

// NewTrackerHTTP creates the HTTP client for a tracker with a resolved route.
// The process environment applies when neither a proxy nor a solver is selected.
func NewTrackerHTTP(policy httpx.Policy, solver *httpx.Solver) (*httpx.Client, error) {
	policy.EnvironmentProxy = policy.Proxy == nil && solver == nil
	return httpx.New(policy)
}

// NewTrackerHTTPWithDefault resolves the default tracker route for a
// long-lived client without a solver. The process environment applies when
// the resolver selects no proxy.
func NewTrackerHTTPWithDefault(policy httpx.Policy, resolve httpx.ProxyResolver) (*httpx.EgressClient, error) {
	policy.EnvironmentProxy = true
	return httpx.NewWithEgress(policy, resolve)
}
