package main

import (
	"fmt"

	"github.com/gpdl49/bonnyread/internal/app"
)

func readSettingsPreviewSource(cfg bootstrapConfig, name string) (app.SettingsPreviewSource, error) {
	originVar := "BONNYREAD_" + name + "_PREVIEW_ORIGIN"
	keyVar := "BONNYREAD_" + name + "_PREVIEW_KEY"
	origin, key := cfg.value(originVar), cfg.value(keyVar)
	if (origin == "") != (key == "") {
		return app.SettingsPreviewSource{}, fmt.Errorf("configure %s with %s or %s_FILE", originVar, keyVar, keyVar)
	}
	return app.SettingsPreviewSource{Origin: origin, Key: key}, nil
}
