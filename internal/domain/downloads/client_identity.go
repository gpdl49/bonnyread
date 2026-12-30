package downloads

import (
	"context"
	"errors"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

const DetailClientTargetChanged = "download_client_target_changed"

var ErrClientTargetChanged = errors.New("the download client's saved identity is missing or no longer configured")

// VerifyTorrentTarget checks the persisted route immediately before an effect.
// The caller must use the connection that supplied expected, or one verified
// to have the same target. A legacy job can use its Download's own target.
func VerifyTorrentTarget(ctx context.Context, catalog *ent.Client, expected string) error {
	current, err := torrenttransport.CurrentTarget(ctx, catalog)
	if err != nil {
		return err
	}
	if expected == "" || current != expected {
		return ErrClientTargetChanged
	}
	return nil
}

// RecordClientTargetBlocked exposes the refusal through the existing Download
// events endpoint. It records the action without URLs, hashes or credentials.
func RecordClientTargetBlocked(ctx context.Context, tx *store.Tx, id, action string) error {
	return tx.Catalog.DownloadEvent.Create().SetDownloadID(id).SetType("client_action_blocked").
		SetReason(DetailClientTargetChanged).SetDetail(action).Exec(ctx)
}

// BindObservedUsenetTarget persists the endpoint after an exact-marker read
// from that connection. The caller checks the running job in the same transaction.
func BindObservedUsenetTarget(ctx context.Context, tx *store.Tx, row *ent.Download, target string) (*ent.Download, error) {
	return tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version),
		download.AddIntent(true), download.Or(download.UsenetTargetIsNil(), download.UsenetTargetEQ(""))).
		SetUsenetTarget(target).AddVersion(1).Save(ctx)
}
