package torrent

import (
	"errors"
	"path/filepath"
	"testing"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge/delugetest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent/rtorrenttest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission/transmissiontest"
)

func TestMappedTorrentCapabilities(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	const remote = "/client/downloads"
	paths, err := pathmap.New([]pathmap.Mapping{{Local: root, Remote: remote}})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []qbittorrent.AuthMode{qbittorrent.Cookie, qbittorrent.Bearer, qbittorrent.Qui, TransmissionMode, DelugeMode, RTorrentMode, BlackholeMode} {
		t.Run(string(mode), func(t *testing.T) {
			var config qbittorrent.Config
			var transport Downloader
			hash := managedHash
			switch mode {
			case TransmissionMode:
				fake := transmissiontest.New(remote)
				t.Cleanup(fake.Close)
				config = qbittorrent.Config{Mode: mode, URL: fake.URL, User: transmissiontest.Username, Secret: transmissiontest.Secret}
				fake.Set(hash, transmissiontest.Torrent{"labels": []string{qbittorrent.Category},
					"files": []map[string]any{{"name": "movie.mkv", "length": 9}}, "wanted": []int{1}})
			case DelugeMode:
				fake := delugetest.New(remote)
				t.Cleanup(fake.Close)
				config = qbittorrent.Config{Mode: mode, URL: fake.URL, Secret: delugetest.Secret}
				fake.Set(hash, delugetest.Torrent{"state": "Downloading", "files": []map[string]any{{"index": 0, "path": "movie.mkv", "size": 9}}, "file_priorities": []int{4}})
			case RTorrentMode:
				fake := rtorrenttest.New(remote)
				t.Cleanup(fake.Close)
				config = qbittorrent.Config{Mode: mode, URL: fake.Endpoint(), User: rtorrenttest.Username, Secret: rtorrenttest.Secret}
				fake.Set(hash, rtorrenttest.Torrent{"d.name": "movie.mkv"})
				fake.SetFiles(hash, rtorrenttest.File{Path: "movie.mkv", Size: 9, Priority: 1})
			case BlackholeMode:
				transport = blackholeDownloader{}
			default:
				fake := qbtest.New(remote, mode)
				t.Cleanup(fake.Close)
				config, hash = fake.Config(), qbtest.Hash
				fake.SetFiles([]qbittorrent.File{{Index: 0, Name: "movie.mkv", Size: 9, Priority: 1}})
			}
			if transport == nil {
				client, err := NewTransports().Open(config, root)
				if err != nil {
					t.Fatal(err)
				}
				transport = client
				t.Cleanup(client.CloseIdleConnections)
			}
			switch mode {
			case qbittorrent.Cookie, qbittorrent.Bearer, qbittorrent.Qui:
				if _, err := transport.Add(ctx, qbittorrent.AddRequest{URL: "magnet:?xt=urn:btih:" + hash,
					Category: qbittorrent.Category, SavePath: filepath.Join(remote, "fixture")}); err != nil {
					t.Fatal(err)
				}
			}
			direct := dlclient.TorrentAdapter{Transport: transport, Kind: Kind(mode)}
			mapped := dlclient.TorrentAdapter{Transport: WithPathMap(transport, paths), Kind: Kind(mode)}
			if got, want := mapped.Caps(), direct.Caps(); got != want {
				t.Fatalf("mapped caps = %+v, want %+v", got, want)
			}
			for name, adapter := range map[string]dlclient.TorrentAdapter{"direct": direct, "mapped": mapped} {
				t.Run(name, func(t *testing.T) {
					ref := dlclient.ClientRef(hash)
					caps := adapter.Caps()
					files, fileErr := adapter.Files(ctx, ref)
					if caps.FileSelection && (fileErr != nil || len(files) != 1 || files[0].Path != "movie.mkv") {
						t.Fatalf("files = %+v, %v, want torrent-relative path", files, fileErr)
					}
					for _, call := range []struct {
						name      string
						supported bool
						err       error
					}{
						{"files", caps.FileSelection, fileErr},
						{"skip", caps.FileSelection, adapter.SkipFiles(ctx, ref, []int{0})},
						{"stop", caps.Stop, adapter.Stop(ctx, ref)},
						{"start", caps.Stop, adapter.Start(ctx, ref)},
						{"reannounce", caps.Reannounce, adapter.Reannounce(ctx, ref)},
						{"add label", caps.Labels == dlclient.LabelTags, adapter.AddLabels(ctx, ref, []string{"fixture"})},
						{"remove label", caps.Labels == dlclient.LabelTags, adapter.RemoveLabels(ctx, ref, []string{"fixture"})},
					} {
						if call.supported && call.err != nil || !call.supported && !errors.Is(call.err, dlclient.ErrUnsupported) {
							t.Errorf("%s (supported %t) = %v", call.name, call.supported, call.err)
						}
					}
				})
			}
		})
	}
}
