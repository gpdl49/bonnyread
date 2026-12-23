// Package openapi embeds the draft contracts, which are not published. A server
// that does not import it contains neither document.
package openapi

import _ "embed"

//go:embed p1-requests.yaml
var Requests []byte

//go:embed p1-request-quotas.yaml
var RequestQuotas []byte

//go:embed p1-request-discovery.yaml
var RequestDiscovery []byte

//go:embed p1-request-policy.yaml
var RequestPolicy []byte
