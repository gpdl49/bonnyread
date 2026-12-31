package catalogrow

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// ExternalIdentity matches a provider reference in any state. An alias carries
// its surviving catalogue owner, including after a second fold.
func ExternalIdentity(provider, namespace, value string) predicate.ExternalID {
	return ExternalIdentities(provider, []string{namespace}, []string{value})
}

// ExternalIdentities is the batched form of an identity lookup.
func ExternalIdentities(provider string, namespaces, values []string) predicate.ExternalID {
	return externalid.And(externalid.ProviderEQ(provider), externalid.NamespaceIn(namespaces...), externalid.ValueIn(values...))
}
