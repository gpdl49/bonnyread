package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
)

// TestTorrentAddUsesTypedPayloads crosses the add boundary: fetched bytes
// become a typed payload (DLD-019), reach the synthetic qBittorrent WebAPI
// unchanged, and non-torrent payloads, including inactive DDL link groups,
// are rejected without a client request.
func TestTorrentAddUsesTypedPayloads(t *testing.T) {
	server := qbtest.New(t.TempDir(), qbittorrent.Cookie)
	defer server.Close()
	transport, err := qbittorrent.New(server.Config())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	client := downloads.TorrentDownloadClient{Adapter: dlclient.TorrentAdapter{Transport: torrenttransport.WebAPIDownloader{Client: transport}, Root: root, Category: qbittorrent.Category}}
	ctx := context.Background()

	magnet := "MAGNET:?xt=urn:btih:" + qbtest.Hash + "&tr=https%3A%2F%2Ftracker.example%2Fannounce%3Fpasskey%3Dsynthetic"
	if _, err := client.Add(ctx, "dl-magnet", []byte(magnet)); err != nil {
		t.Fatal(err)
	}
	if add := server.LastAdd(); add.URL != magnet || add.File != "" || add.SavePath != filepath.Join(root, qbittorrent.Category, "dl-magnet") {
		t.Fatalf("magnet add = %+v", add)
	}
	metainfo := "d8:announce48:https://tracker.example/announce?passkey=synthetic4:infode"
	if _, err := client.Add(ctx, "dl-file", []byte(metainfo)); err != nil {
		t.Fatal(err)
	}
	if add := server.LastAdd(); add.File != metainfo || add.URL != "" {
		t.Fatalf("file add = %+v", add)
	}
	_, before, _ := server.Counts()
	for _, p := range []payload.Payload{
		payload.NZB{Document: payload.NewSecret("<nzb/>")},
		payload.LinkGroups{Groups: []payload.LinkGroup{{Links: []payload.Link{{Host: "hosta", URL: payload.NewSecret("https://hosta.example/f")}}}}},
		nil,
	} {
		_, err := client.AddPayload(ctx, payload.AddRequest{Marker: "dl-other", Payload: p})
		if !errors.Is(err, nzbfast.ErrRejected) || strings.Contains(err.Error(), "hosta") {
			t.Fatalf("%v: %v", p, err)
		}
	}
	if _, after, _ := server.Counts(); after != before {
		t.Fatalf("rejected payloads reached the client: %d adds", after-before)
	}
}
