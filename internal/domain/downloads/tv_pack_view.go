package downloads

import (
	"time"

	"github.com/google/uuid"
)

type PackReservation struct {
	ID                    uuid.UUID
	CreatedAt             time.Time
	TitleSlotID, SeasonID int64
	RootFolderID          string
	FullSeason            bool
	Phase                 string
	Version               int64
	HeldClaims            []PackHeldClaim
	RecoveryReason        string
	CoveredEpisodes       []int
}

type PackHeldClaim struct {
	ItemSlotID int64
	Episode    int
	Gain       bool
}

type PackReservationPage struct {
	Items      []PackReservation
	NextCursor string
}

type PackRetryResult struct {
	ID      uuid.UUID
	Version int64
}
