package app

import (
	"context"
	"net/http"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/repo"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const (
	// defaultBlackholeMaxAge is the seeded max_age threshold (DLD-059).
	defaultBlackholeMaxAge = 7 * 24 * 60 * 60
	maxBlackholeMaxAge     = 365 * 24 * 60 * 60
)

func blackholeResponse(hole *model.BlackholeClient) *gen.TorrentBlackholeSettings {
	if hole == nil {
		return nil
	}
	settle, maxAge, magnets := hole.SettleSeconds, blackholeMaxAge(hole), hole.SaveMagnetFiles
	action := gen.TorrentBlackholeSettingsMaxAgeAction(blackholeMaxAgeAction(hole))
	return &gen.TorrentBlackholeSettings{WatchDir: hole.WatchDir, CompletedDir: hole.CompletedDir, SettleSeconds: &settle,
		MaxAgeSeconds: &maxAge, MaxAgeAction: &action, SaveMagnetFiles: &magnets}
}

// blackholeMaxAge is the max_age threshold in seconds; zero is off.
func blackholeMaxAge(hole *model.BlackholeClient) int64 {
	if hole == nil || hole.MaxAgeSeconds == nil {
		return defaultBlackholeMaxAge
	}
	return *hole.MaxAgeSeconds
}

func blackholeMaxAgeAction(hole *model.BlackholeClient) string {
	if hole == nil || hole.MaxAgeAction == "" {
		return "notify"
	}
	return hole.MaxAgeAction
}

// validateBlackhole pins both folders on this node and records this node's
// blackhole identity as the owner.
func (app *App) validateBlackhole(input gen.TorrentBlackholeSettings) (*model.BlackholeClient, error) {
	invalid := func(detail string) error { return problem(http.StatusUnprocessableEntity, "validation_failed", detail) }
	if !app.blackholeOwner.Valid() {
		return nil, invalid("This node has no blackhole identity.")
	}
	maxAge := int64(defaultBlackholeMaxAge)
	if input.MaxAgeSeconds != nil {
		maxAge = *input.MaxAgeSeconds
	}
	if maxAge < 0 || maxAge > maxBlackholeMaxAge {
		return nil, invalid("Enter a maximum age from 0 (off) to 31536000 seconds.")
	}
	action := gen.TorrentBlackholeSettingsMaxAgeActionNotify
	if input.MaxAgeAction != nil {
		action = *input.MaxAgeAction
	}
	if !action.Valid() {
		return nil, invalid("Choose notify or fail for the maximum age.")
	}
	settle := int64(downloads.DefaultBlackholeSettle)
	if input.SettleSeconds != nil {
		settle = *input.SettleSeconds
	}
	if settle < 1 || settle > 86400 {
		return nil, invalid("Enter a settle time from 1 to 86400 seconds.")
	}
	watch, completed := strings.TrimSpace(input.WatchDir), strings.TrimSpace(input.CompletedDir)
	watchPin, err := repo.PinBlackholeRoot(watch)
	if err != nil {
		return nil, invalid("The watch folder must be an existing directory, given as an absolute path without symlinks.")
	}
	completedPin, err := repo.PinBlackholeRoot(completed)
	if err != nil {
		return nil, invalid("The completed folder must be an existing directory, given as an absolute path without symlinks.")
	}
	if completed == app.downloadDir || !pathmap.Within(app.downloadDir, completed) {
		return nil, invalid("The completed folder must be inside the download folder.")
	}
	if watchPin == completedPin || pathmap.Within(watch, completed) || pathmap.Within(completed, watch) {
		return nil, invalid("The watch and completed folders must not overlap.")
	}
	return &model.BlackholeClient{
		WatchDir: watch, CompletedDir: completed, SettleSeconds: settle,
		MaxAgeSeconds: &maxAge, MaxAgeAction: string(action), SaveMagnetFiles: input.SaveMagnetFiles != nil && *input.SaveMagnetFiles,
		Node: app.blackholeOwner.Node, Namespace: app.blackholeOwner.Namespace,
		WatchPin:     model.FileID{Device: watchPin.Device, Inode: watchPin.Inode},
		CompletedPin: model.FileID{Device: completedPin.Device, Inode: completedPin.Inode},
	}, nil
}

// syncBlackholeAgePolicy writes the blackhole's max_age setting onto the
// default max_age policy (DLD-059): 0 disables it; fail blocklists and
// searches again.
func syncBlackholeAgePolicy(ctx context.Context, tx *store.Tx, hole *model.BlackholeClient) error {
	if hole == nil {
		return nil
	}
	maxAge, action := blackholeMaxAge(hole), policy.Notify
	params, err := encodeJSON(policy.ActionParams{})
	if err != nil {
		return err
	}
	if blackholeMaxAgeAction(hole) == "fail" {
		action = policy.Fail
		if params, err = encodeJSON(policy.ActionParams{Blocklist: true, Search: true}); err != nil {
			return err
		}
	}
	update := tx.Catalog.DownloadPolicy.Update().Where(downloadpolicy.IDEQ(policy.DefaultBlackholeAgeID)).
		SetEnabled(maxAge > 0).SetAction(downloadpolicy.Action(action)).SetActionParams(params)
	if maxAge > 0 {
		update.SetAfterSeconds(maxAge)
	}
	_, err = update.Save(ctx)
	return err
}
