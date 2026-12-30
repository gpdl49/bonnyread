package store

import (
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
)

// BlackholeOwner is a node's locally provisioned blackhole identity. Both
// UUIDs come from that node's own configuration, never from the shared
// database, so a replica or a cloned volume cannot claim another node's
// blackhole.
type BlackholeOwner struct{ Node, Namespace uuid.UUID }

// Valid reports whether both identities are set.
func (o BlackholeOwner) Valid() bool { return o.Node != uuid.Nil && o.Namespace != uuid.Nil }

// BlackholeBinding is a saved torrent blackhole: the owner that saved it, its
// canonical watch and completed folders and their pinned identities.
type BlackholeBinding struct {
	Node, Namespace        uuid.UUID
	Watch, Completed       string
	WatchPin, CompletedPin blackhole.FileID
}
