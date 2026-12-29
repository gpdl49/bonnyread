//go:build linux || darwin || windows

// The desktop interoperability fixture serves Bonnyread's real handlers
// against disposable SQLite state. It does not start background workers.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: pairing-server FIXTURE_DIR SOCKET READY_FILE")
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		log.Fatal(err)
	}
}

func run(dir, socket, readyFile string) error {
	// Windows pipes have no group: the DACL admits this account.
	var group string
	if runtime.GOOS != "windows" {
		found, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
		if err != nil {
			return err
		}
		group = found.Name
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	origin := "http://" + listener.Addr().String()
	// Startup requires adapter configuration. Confine their origins to
	// this same loopback listener and use synthetic credentials.
	config := app.Config{
		IndexerOrigin:  origin,
		IndexerKey:     "synthetic-indexer-key",
		NZBFastOrigin:  origin,
		NZBFastKey:     "synthetic-downloader-key",
		TVDBOrigin:     origin,
		TMDbOrigin:     origin,
		StateDir:       filepath.Join(dir, "state"),
		DownloadDir:    filepath.Join(dir, "downloads"),
		LibraryDir:     filepath.Join(dir, "library"),
		ListenAddress:  listener.Addr().String(),
		PublicOrigin:   origin,
		LocalPairing:   true,
		DisableScripts: true,
	}
	for _, path := range []string{config.StateDir, config.DownloadDir, config.LibraryDir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	core, err := app.Open(ctx, config)
	cancel()
	if err != nil {
		return err
	}
	defer core.Close()

	api, err := requestapi.New(core, origin,
		core.RequestAPI(),
		core, // Quotas
		core, // Policies
		core, // Discovery
		core, // Issues
		core, // Staged notifications
	)
	if err != nil {
		return err
	}
	local, err := localpeer.Listen(socket, group, nil, httpapi.NewLocalPairingHandler(core))
	if err != nil {
		return err
	}
	defer local.Close()
	public := &http.Server{
		Handler:           api,
		ReadHeaderTimeout: 5 * time.Second,
	}
	defer public.Close()

	done := make(chan error, 2)
	go func() { done <- local.Serve() }()
	go func() { done <- public.Serve(listener) }()
	// Rename the complete address into place once both listeners are bound.
	if err := os.WriteFile(readyFile+".tmp", []byte(listener.Addr().String()), 0600); err != nil {
		return err
	}
	if err := os.Rename(readyFile+".tmp", readyFile); err != nil {
		return err
	}
	return errors.Join(errors.New("fixture listener stopped"), <-done)
}
