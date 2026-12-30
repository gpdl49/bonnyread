package app

import (
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func blackholeResponse(hole *model.BlackholeClient) *gen.TorrentBlackholeSettings {
	if hole == nil {
		return nil
	}
	settle, maxAge, magnets := hole.SettleSeconds, downloads.BlackholeMaxAge(hole), hole.SaveMagnetFiles
	action := gen.TorrentBlackholeSettingsMaxAgeAction(downloads.BlackholeMaxAgeAction(hole))
	return &gen.TorrentBlackholeSettings{WatchDir: hole.WatchDir, CompletedDir: hole.CompletedDir, SettleSeconds: &settle,
		MaxAgeSeconds: &maxAge, MaxAgeAction: &action, SaveMagnetFiles: &magnets}
}

func (app *App) validateBlackhole(input gen.TorrentBlackholeSettings) (*model.BlackholeClient, error) {
	var action *string
	if input.MaxAgeAction != nil {
		value := string(*input.MaxAgeAction)
		action = &value
	}
	hole, err := downloads.ValidateBlackhole(app.blackholeOwner, app.downloadDir, downloads.BlackholeInput{
		WatchDir: input.WatchDir, CompletedDir: input.CompletedDir, SettleSeconds: input.SettleSeconds,
		MaxAgeSeconds: input.MaxAgeSeconds, MaxAgeAction: action, SaveMagnetFiles: input.SaveMagnetFiles,
	})
	if err != nil {
		return nil, problem(http.StatusUnprocessableEntity, "validation_failed", err.Error())
	}
	return hole, nil
}
