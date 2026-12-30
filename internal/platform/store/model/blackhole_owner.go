package model

import "github.com/google/uuid"

// BlackholeOwner is a node's locally provisioned blackhole identity. Both
// UUIDs come from that node's own configuration, never from the shared
// database, so a replica or a cloned volume cannot claim another node's
// blackhole.
type BlackholeOwner struct{ Node, Namespace uuid.UUID }

// Valid reports whether both identities are set.
func (o BlackholeOwner) Valid() bool { return o.Node != uuid.Nil && o.Namespace != uuid.Nil }
