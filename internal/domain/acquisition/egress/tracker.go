package egress

import (
	"net/url"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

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

// NewTrackerSearchHTTP isolates public search traffic while retaining the
// configured site's egress. Resolve the environment route for the configured
// site so NO_PROXY on the extra origin cannot bypass an applicable proxy.
func NewTrackerSearchHTTP(policy httpx.Policy, base *url.URL, solver *httpx.Solver) (*httpx.Client, error) {
	if policy.Proxy == nil && solver == nil {
		proxy, err := httpx.EnvironmentProxyFor(base)
		if err != nil {
			return nil, err
		}
		policy.Proxy = proxy
	}
	policy.EnvironmentProxy = false
	policy.Class = httpx.Untrusted
	policy.ProxyResolvesPublicNames = true
	return httpx.New(policy)
}
