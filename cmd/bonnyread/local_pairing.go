package main

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/service"
)

func localPairingConfig(cfg bootstrapConfig) (string, []string, error) {
	path := cfg.value("BONNYREAD_LOCAL_ENDPOINT")
	raw := cfg.value("BONNYREAD_LOCAL_PAIRING_PRINCIPALS")
	if path == "" {
		if raw != "" {
			return "", nil, errors.New("BONNYREAD_LOCAL_PAIRING_PRINCIPALS requires BONNYREAD_LOCAL_ENDPOINT")
		}
		return "", nil, nil
	}
	if !localpeer.Supported {
		return "", nil, localpeer.ErrUnsupported
	}
	var principals []string
	if raw != "" {
		for _, name := range strings.Split(raw, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				return "", nil, errors.New("BONNYREAD_LOCAL_PAIRING_PRINCIPALS must contain comma-separated OS usernames")
			}
			principals = append(principals, name)
		}
	}
	return path, principals, nil
}

func openLocalPairing(path, stateDir string, principals []string, core *app.App) (*localpeer.Endpoint, error) {
	if path == "default" && runtime.GOOS == "windows" {
		path = service.WindowsLocalEndpoint
	} else if path == "default" {
		state, err := filepath.EvalSymlinks(stateDir)
		if err != nil {
			return nil, err
		}
		path = filepath.Join(state, "run", "bonnyread.sock")
	}
	return localpeer.Listen(path, "bonnyread", principals, httpapi.NewLocalPairingHandler(core))
}
