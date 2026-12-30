package repo

import (
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
)

// BlackholeBinding is a saved torrent blackhole: the owner that saved it, its
// canonical watch and completed folders and their pinned identities.
type BlackholeBinding struct {
	Node, Namespace        uuid.UUID
	Watch, Completed       string
	WatchPin, CompletedPin blackhole.FileID
}
