package downloads

import (
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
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
	TargetEpisodes        []int
	Torrent               map[string]any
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

func TargetQueueDownloads() predicate.Download {
	return download.Or(downloadrow.DownloadNonTerminal(), download.And(download.HasTvPack(),
		download.TorrentTargetNEQ(""), download.RetentionEQ(download.RetentionSeeding)))
}

func TorrentPackTargetBody(row *ent.Download) map[string]any {
	if row.Edges.TvPack == nil || row.TorrentTarget == "" {
		return nil
	}
	return TorrentBody(row, nil)
}
