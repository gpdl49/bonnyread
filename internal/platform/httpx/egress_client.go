package httpx

import (
	"context"
	"net/http"
	"sync"
)

// ProxyResolver returns the current route and its revision.
type ProxyResolver func(context.Context) (*Proxy, string, error)

// EgressClient keeps HTTP connection pools scoped to the current route.
type EgressClient struct {
	policy  Policy
	resolve ProxyResolver

	mu       sync.Mutex
	client   *Client
	revision string
}

func NewWithEgress(policy Policy, resolve ProxyResolver) (*EgressClient, error) {
	client, err := New(policy)
	if err != nil {
		return nil, err
	}
	return &EgressClient{policy: policy, resolve: resolve, client: client, revision: "direct"}, nil
}

func (c *EgressClient) Do(req *http.Request) (*http.Response, error) {
	client, err := c.transport(req.Context())
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

func (c *EgressClient) transport(ctx context.Context) (*Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.resolve == nil {
		return c.client, nil
	}
	proxy, revision, err := c.resolve(ctx)
	if err != nil {
		return nil, err
	}
	if c.revision == revision {
		return c.client, nil
	}
	policy := c.policy
	policy.Proxy = proxy
	client, err := New(policy)
	if err != nil {
		return nil, err
	}
	c.client.CloseIdleConnections()
	c.client, c.revision = client, revision
	return client, nil
}

func (c *EgressClient) CloseIdleConnections() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.client.CloseIdleConnections()
}

// ProbeTarget uses the same configured route and TLS policy as Do.
func (c *EgressClient) ProbeTarget(ctx context.Context, origin string) (ProbeTarget, bool) {
	policy, route := c.policy, "direct"
	if c.resolve != nil {
		proxy, revision, err := c.resolve(ctx)
		if err != nil {
			return ProbeTarget{}, false
		}
		policy.Proxy, route = proxy, revision
	}
	return NewProbeTarget(origin, policy, route)
}
