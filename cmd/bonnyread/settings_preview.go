package main

import (
	"fmt"
	"os"

	"github.com/gpdl49/bonnyread/internal/app"
)

func readSettingsPreviewSource(name string) (app.SettingsPreviewSource, error) {
	originVar := "BONNYREAD_" + name + "_PREVIEW_ORIGIN"
	keyFileVar := "BONNYREAD_" + name + "_PREVIEW_KEY_FILE"
	origin, keyFile := os.Getenv(originVar), os.Getenv(keyFileVar)
	if origin == "" && keyFile == "" {
		return app.SettingsPreviewSource{}, nil
	}
	if origin == "" || keyFile == "" {
		return app.SettingsPreviewSource{}, fmt.Errorf("configure both %s and %s", originVar, keyFileVar)
	}
	key, err := readSecret(keyFileVar)
	if err != nil {
		return app.SettingsPreviewSource{}, err
	}
	return app.SettingsPreviewSource{Origin: origin, Key: key}, nil
}
