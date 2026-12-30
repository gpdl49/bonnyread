package torrent

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type SeedSettings struct {
	Removal             string
	RemoveLinkedData    bool
	SeedMode            string
	SeedRatio           float64
	SeedSeconds         int64
	StallPublicSeconds  int64
	StallPrivateSeconds int64
	SeedPollSeconds     int64
}

func settingsFromRow(row *ent.TorrentClient) SeedSettings {
	return SeedSettings{
		Removal: string(row.Removal), RemoveLinkedData: row.RemoveLinkedData,
		SeedMode: string(row.SeedMode), SeedRatio: row.SeedRatio, SeedSeconds: row.SeedSeconds,
		StallPublicSeconds: row.StallPublicSeconds, StallPrivateSeconds: row.StallPrivateSeconds, SeedPollSeconds: row.SeedPollSeconds,
	}
}

// SaveSettings uses the caller's transaction for the singleton and its policies.
func SaveSettings(ctx context.Context, tx *store.Tx, config qbittorrent.Config, hole *model.BlackholeClient, input *SeedSettings,
	syncStalls func(context.Context, *store.Tx, int64, int64) error,
	syncBlackholeAge func(context.Context, *store.Tx, *model.BlackholeClient) error) (SeedSettings, error) {
	// The blackhole folders are not stored as credentials.
	storedUser, storedSecret := config.User, config.Secret
	if hole != nil {
		storedUser, storedSecret = "", ""
	}
	saved := defaultSeedingSettings()
	if current, err := ReadSettings(ctx, tx.Catalog); err != nil {
		return SeedSettings{}, err
	} else if current != nil {
		saved = settingsFromRow(current)
	}
	if input != nil {
		saved = *input
	}
	// Both supported databases accept numbered parameters. Upsert the
	// singleton atomically when two replicas receive an initial save.
	_, err := tx.SQL.ExecContext(ctx, `INSERT INTO torrent_clients (id, url, mode, username, secret,
				removal, remove_linked_data, seed_mode, seed_ratio, seed_seconds, stall_public_seconds, stall_private_seconds, seed_poll_seconds)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (id) DO UPDATE SET url = excluded.url, mode = excluded.mode,
				username = excluded.username, secret = excluded.secret, removal = excluded.removal,
				remove_linked_data = excluded.remove_linked_data, seed_mode = excluded.seed_mode,
				seed_ratio = excluded.seed_ratio, seed_seconds = excluded.seed_seconds,
				stall_public_seconds = excluded.stall_public_seconds, stall_private_seconds = excluded.stall_private_seconds,
				seed_poll_seconds = excluded.seed_poll_seconds`, MovieClientID,
		config.URL, string(config.Mode), storedUser, storedSecret,
		string(saved.Removal), saved.RemoveLinkedData, string(saved.SeedMode), saved.SeedRatio, saved.SeedSeconds,
		saved.StallPublicSeconds, saved.StallPrivateSeconds, saved.SeedPollSeconds)
	if err != nil {
		return SeedSettings{}, err
	}
	if input != nil {
		if err := syncStalls(ctx, tx, saved.StallPublicSeconds, saved.StallPrivateSeconds); err != nil {
			return SeedSettings{}, err
		}
	}
	if err := syncBlackholeAge(ctx, tx, hole); err != nil {
		return SeedSettings{}, err
	}
	update := tx.Catalog.TorrentClient.UpdateOneID(MovieClientID)
	if hole != nil {
		update.SetBlackhole(hole)
	} else {
		update.ClearBlackhole()
	}
	if err := update.Exec(ctx); err != nil {
		return SeedSettings{}, err
	}
	return saved, nil
}

func DeleteSettings(ctx context.Context, tx *store.Tx) (int, error) {
	return tx.Catalog.TorrentClient.Delete().Where(torrentclient.IDEQ(MovieClientID)).Exec(ctx)
}

// defaultSeedingSettings are the schema defaults for a new client.
func defaultSeedingSettings() SeedSettings {
	return SeedSettings{Removal: "remove", SeedMode: "ratio_or_time",
		SeedRatio: 1, SeedSeconds: 259200, StallPublicSeconds: 21600, StallPrivateSeconds: 86400, SeedPollSeconds: 300}
}
