package app

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (app *App) torrentClient(ctx context.Context) (*torrenttransport.Connection, error) {
	return app.torrent.Connection(ctx, app.store.Catalog, app.downloadDir, app.blackholeOwner)
}

func (app *App) closeTorrentClient() { app.torrent.Close() }

func (app *App) GetTorrentClient(ctx context.Context) (gen.TorrentClient, error) {
	row, err := torrenttransport.ReadSettings(ctx, app.store.Catalog)
	if err != nil || row == nil {
		return gen.TorrentClient{}, err
	}
	mode := gen.TorrentClientMode(row.Mode)
	seeding := seedingSettings(row)
	return gen.TorrentClient{Configured: torrenttransport.HasCredentials(row), Url: &row.URL, Mode: &mode, Seeding: &seeding,
		Blackhole: blackholeResponse(row.Blackhole)}, nil
}

func seedingSettings(row *ent.TorrentClient) gen.TorrentSeedingSettings {
	return gen.TorrentSeedingSettings{
		Removal: gen.TorrentSeedingSettingsRemoval(row.Removal), RemoveLinkedData: row.RemoveLinkedData,
		SeedMode: gen.SeedObligationMode(row.SeedMode), SeedRatio: row.SeedRatio, SeedSeconds: row.SeedSeconds,
		StallPublicSeconds: row.StallPublicSeconds, StallPrivateSeconds: row.StallPrivateSeconds, SeedPollSeconds: row.SeedPollSeconds,
	}
}

func seedSettingsResponse(value torrenttransport.SeedSettings) gen.TorrentSeedingSettings {
	return gen.TorrentSeedingSettings{
		Removal: gen.TorrentSeedingSettingsRemoval(value.Removal), RemoveLinkedData: value.RemoveLinkedData,
		SeedMode: gen.SeedObligationMode(value.SeedMode), SeedRatio: value.SeedRatio, SeedSeconds: value.SeedSeconds,
		StallPublicSeconds: value.StallPublicSeconds, StallPrivateSeconds: value.StallPrivateSeconds, SeedPollSeconds: value.SeedPollSeconds,
	}
}

func validSeedingSettings(s gen.TorrentSeedingSettings) bool {
	return s.Removal.Valid() && seeding.ValidMode(string(s.SeedMode)) &&
		s.SeedRatio >= 0 && s.SeedRatio <= 100 && s.SeedSeconds >= 0 && s.SeedSeconds <= 31536000 &&
		s.StallPublicSeconds >= 60 && s.StallPublicSeconds <= 2592000 &&
		s.StallPrivateSeconds >= 60 && s.StallPrivateSeconds <= 2592000 &&
		s.SeedPollSeconds >= 1 && s.SeedPollSeconds <= 86400
}

func (app *App) ReplaceTorrentClient(ctx context.Context, input gen.TorrentClientInput) (gen.TorrentClient, error) {
	if !input.Mode.Valid() {
		// The public API decides which transports can be saved.
		return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Choose a supported connection.")
	}
	var config qbittorrent.Config
	var hole *model.BlackholeClient
	if qbittorrent.AuthMode(input.Mode) == torrenttransport.BlackholeMode {
		if input.Url != nil || input.Username != nil || input.Secret != nil || input.Blackhole == nil {
			return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter the watch and completed folders, without a URL or credentials.")
		}
		var err error
		if hole, err = app.validateBlackhole(*input.Blackhole); err != nil {
			return gen.TorrentClient{}, err
		}
		config = torrenttransport.BlackholeConfig(hole)
	} else {
		if input.Url == nil || input.Blackhole != nil {
			return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a base URL and credentials for the selected authentication mode.")
		}
		config = qbittorrent.Config{URL: strings.TrimRight(strings.TrimSpace(*input.Url), "/"), Mode: qbittorrent.AuthMode(input.Mode)}
		if input.Secret != nil {
			config.Secret = *input.Secret
		}
		if input.Username != nil {
			config.User = *input.Username
		}
		client, err := app.torrent.Transports().Open(config, app.downloadDir)
		if err != nil {
			return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a base URL and credentials for the selected authentication mode.")
		}
		client.CloseIdleConnections()
	}
	if input.Seeding != nil && !validSeedingSettings(*input.Seeding) {
		return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter seeding settings within the allowed ranges.")
	}
	var seedInput *torrenttransport.SeedSettings
	if input.Seeding != nil {
		value := *input.Seeding
		seedInput = &torrenttransport.SeedSettings{
			Removal: string(value.Removal), RemoveLinkedData: value.RemoveLinkedData,
			SeedMode: string(value.SeedMode), SeedRatio: value.SeedRatio, SeedSeconds: value.SeedSeconds,
			StallPublicSeconds: value.StallPublicSeconds, StallPrivateSeconds: value.StallPrivateSeconds, SeedPollSeconds: value.SeedPollSeconds,
		}
	}

	var saved gen.TorrentSeedingSettings
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		values, err := torrenttransport.SaveSettings(ctx, tx, config, hole, seedInput, downloads.SyncStallPolicies, syncBlackholeAgePolicy)
		if err != nil {
			return err
		}
		saved = seedSettingsResponse(values)

		if err := app.downloadWorkers().SyncPollSchedules(ctx, tx); err != nil {
			return err
		}
		return outboundSettingsChange(audit, "torrent_client", "updated", torrenttransport.MovieClientID)
	})
	if err != nil {
		return gen.TorrentClient{}, err
	}
	app.closeTorrentClient()
	mode := gen.TorrentClientMode(config.Mode)
	return gen.TorrentClient{Configured: true, Url: &config.URL, Mode: &mode, Seeding: &saved, Blackhole: blackholeResponse(hole)}, nil
}

func (app *App) DeleteTorrentClient(ctx context.Context) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		count, err := torrenttransport.DeleteSettings(ctx, tx)
		if err != nil || count == 0 {
			return err
		}
		if err := app.schedules().Delete(ctx, tx, downloads.ClientPollKey(torrenttransport.MovieClientID)); err != nil {
			return err
		}
		return outboundSettingsChange(audit, "torrent_client", "deleted", torrenttransport.MovieClientID)
	})
	if err == nil {
		app.closeTorrentClient()
	}
	return err
}

func (app *App) TestTorrentClient(ctx context.Context) (gen.TorrentClientTest, error) {
	connection, err := app.torrentClient(ctx)
	if err != nil {
		return gen.TorrentClientTest{}, err
	}
	if connection == nil {
		return gen.TorrentClientTest{}, problem(http.StatusConflict, "protocol_unsupported", "Configure a torrent client first.")
	}
	version, err := connection.Adapter.Version(ctx)
	switch {
	case errors.Is(err, transmission.ErrVersion):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "This Transmission version is not supported. Use Transmission 4.0.x (RPC v17).")
	case errors.Is(err, rtorrent.ErrVersion):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "This rTorrent version is not supported. Use rTorrent "+rtorrent.Version+".")
	case errors.Is(err, torrenttransport.ErrBlackholeOwner):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "This node does not own the blackhole. Test it on the node that saved it.")
	case connection.Blackhole != nil && err != nil:
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "The blackhole folders are missing or were replaced. Save the client again.")
	case errors.Is(err, deluge.ErrDisconnected):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "The Deluge Web UI is not connected to a daemon. Connect it in the Web UI's connection manager.")
	}
	if err != nil {
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "Could not connect to the torrent client. Check the URL and credentials.")
	}
	return gen.TorrentClientTest{WebApiVersion: version}, nil
}

type torrentSpaceKey struct{}

func (app *App) withTorrentSpace(ctx context.Context) context.Context {
	connection, err := app.torrentClient(ctx)
	if err != nil || connection == nil {
		return ctx
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	sample := evaluate.Space{Location: "downloadClient"}
	space, err := connection.Adapter.FreeSpace(probe)
	if err == nil && health.SameFilesystem(space.SavePath, app.downloadDir) {
		sample.Available = space.Available
	}
	if sample.Available == nil {
		if root, err := os.OpenRoot(app.downloadDir); err == nil {
			sample.Available, _ = availableDirectoryBytes(root)
			root.Close()
		}
	}
	return context.WithValue(ctx, torrentSpaceKey{}, sample)
}

func torrentEvaluationTarget(ctx context.Context, target evaluate.Target, protocol string) evaluate.Target {
	if protocol != "torrent" || len(target.FreeSpace) == 0 {
		return target
	}
	sample, ok := ctx.Value(torrentSpaceKey{}).(evaluate.Space)
	if !ok {
		sample = evaluate.Space{Location: "downloadClient"}
	}
	target.FreeSpace = append([]evaluate.Space{sample}, target.FreeSpace[1:]...)
	return target
}
