package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// transmissionDaemon is a real, disposable Transmission 4.0.x daemon. Give it
// no route to other hosts. dir must have the same path for the daemon and for
// this process, and seedHost is an address of this host that the daemon can
// reach. The tests add and remove their own private torrents only.
type transmissionDaemon struct{ url, user, secret, dir, seedHost string }

func openTransmissionDaemon(t *testing.T) transmissionDaemon {
	t.Helper()
	daemon := transmissionDaemon{url: os.Getenv("BONNYREAD_TEST_TRANSMISSION_URL"), user: os.Getenv("BONNYREAD_TEST_TRANSMISSION_USER"),
		secret: os.Getenv("BONNYREAD_TEST_TRANSMISSION_SECRET"), dir: os.Getenv("BONNYREAD_TEST_TRANSMISSION_DIR"),
		seedHost: os.Getenv("BONNYREAD_TEST_TRANSMISSION_SEED_HOST")}
	if daemon.url == "" {
		t.Skip("set BONNYREAD_TEST_TRANSMISSION_URL, _USER, _SECRET, _DIR and _SEED_HOST to qualify a disposable Transmission daemon")
	}
	dir, err := os.MkdirTemp(daemon.dir, "download-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	daemon.dir = dir
	return daemon
}

// client opens a transport with no session, so its first call negotiates one.
func (d transmissionDaemon) client(t *testing.T) torrenttransport.Downloader {
	t.Helper()
	client, err := torrenttransport.NewTransports().Open(qbittorrent.Config{URL: d.url, Mode: torrenttransport.TransmissionMode, User: d.user, Secret: d.secret}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

// inertTorrent is private metainfo without trackers for random data. The only
// source is a web seed that this process serves, so no peer is involved.
type inertTorrent struct {
	metainfo, payload []byte
	hash              string
	release           func() // Lets the web seed answer.
}

func (d transmissionDaemon) torrent(t *testing.T) inertTorrent {
	t.Helper()
	const piece = 16 << 10
	payload := make([]byte, 4*piece)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	var pieces []byte
	for start := 0; start < len(payload); start += piece {
		sum := sha1.Sum(payload[start : start+piece])
		pieces = append(pieces, sum[:]...)
	}
	info := fmt.Sprintf("d6:lengthi%de4:name9:movie.mp412:piece lengthi%de6:pieces%d:%s7:privatei1ee", len(payload), piece, len(pieces), pieces)
	sum := sha1.Sum([]byte(info))

	gate := make(chan struct{})
	seed := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Logf("web seed request: %s %s", r.Method, r.Header.Get("Range"))
		select {
		case <-gate:
			http.ServeContent(w, r, "movie.mp4", time.Time{}, bytes.NewReader(payload))
		case <-r.Context().Done():
		}
	}))
	listener, err := net.Listen("tcp", net.JoinHostPort(d.seedHost, "0"))
	if err != nil {
		t.Fatal(err)
	}
	seed.Listener.Close()
	seed.Listener = listener
	seed.Start()
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(func() { release(); seed.CloseClientConnections(); seed.Close() })
	url := seed.URL + "/movie.mp4"
	return inertTorrent{metainfo: fmt.Appendf(nil, "d4:info%s8:url-list%d:%se", info, len(url), url), payload: payload,
		hash: hex.EncodeToString(sum[:]), release: release}
}

func TestTransmissionDaemonAdapter(t *testing.T) {
	daemon := openTransmissionDaemon(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	client := daemon.client(t)
	version, err := client.Version(ctx)
	if err != nil || !strings.HasPrefix(version, "4.0.") {
		t.Fatalf("version = %q, %v", version, err)
	}
	t.Logf("qualified Transmission %s", version)
	wrong := daemon
	wrong.secret += "-wrong"
	if _, err := wrong.client(t).Version(ctx); !errors.Is(err, transmission.ErrAuth) {
		t.Fatalf("wrong password = %v", err)
	}
	if err := client.EnsureCategory(ctx, qbittorrent.Category); err != nil {
		t.Fatal(err)
	}
	if space, err := client.FreeSpace(ctx); err != nil || space.Available == nil || *space.Available <= 0 {
		t.Fatalf("free space = %+v, %v", space, err)
	}

	torrent := daemon.torrent(t)
	hash := torrent.hash
	savePath := filepath.Join(daemon.dir, "adapter")
	input := qbittorrent.AddRequest{File: torrent.metainfo, Category: qbittorrent.Category, SavePath: savePath}
	added, err := client.Add(ctx, input)
	if err != nil || added != hash {
		t.Fatalf("add = %q, %v, want %s", added, err, hash)
	}
	t.Cleanup(func() { _ = daemon.client(t).Remove(context.Background(), hash, false) })
	if _, err := client.Add(ctx, input); !errors.Is(err, qbittorrent.ErrRejected) {
		t.Fatalf("duplicate add = %v", err)
	}
	if _, err := client.Add(ctx, qbittorrent.AddRequest{File: []byte("d4:infodee"), Category: qbittorrent.Category, SavePath: savePath}); !errors.Is(err, qbittorrent.ErrRejected) {
		t.Fatalf("corrupt metainfo = %v", err)
	}
	find := func(category, hash string) *qbittorrent.Torrent {
		t.Helper()
		found, err := client.List(ctx, category, hash)
		if err != nil {
			t.Fatal(err)
		}
		for i := range found {
			if hash == "" && found[i].SavePath != savePath {
				continue
			}
			return &found[i]
		}
		return nil
	}
	got := find(qbittorrent.Category, hash)
	if got == nil || got.SavePath != savePath || got.Private == nil || !*got.Private || got.Size != int64(len(torrent.payload)) ||
		got.Ratio != 0 || got.Status() == qbittorrent.Complete {
		t.Fatalf("new torrent = %+v", got)
	}
	// Recovery after a lost add response has only the label and save path.
	if got := find(qbittorrent.Category, ""); got == nil || got.Hash != hash {
		t.Fatalf("listing by label = %+v", got)
	}
	if got := find("another-label", hash); got != nil {
		t.Fatalf("label filter returned %+v", got)
	}

	torrent.release()
	path := filepath.Join(savePath, "movie.mp4")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("last observation = %+v", got)
		}
	})
	waitUntil(t, ctx, func() bool {
		got = find(qbittorrent.Category, hash)
		return got != nil && got.Status() == qbittorrent.Complete && got.SeedingTime > 0
	})
	if data, err := os.ReadFile(got.ContentPath); got.ContentPath != path || err != nil || !bytes.Equal(data, torrent.payload) {
		t.Fatalf("content path = %q, want %q with the payload: %v", got.ContentPath, path, err)
	}
	if got.Downloaded < got.Size {
		t.Fatalf("downloaded %d of %d bytes", got.Downloaded, got.Size)
	}
	if err := client.Remove(ctx, hash, true); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, ctx, func() bool {
		_, err := os.Stat(path)
		return errors.Is(err, os.ErrNotExist) && find(qbittorrent.Category, hash) == nil
	})
	if err := client.Remove(ctx, hash, true); err != nil {
		t.Fatalf("removing an absent torrent = %v", err)
	}

	// Without metadata a magnet must not look like a known public torrent.
	magnet := daemon.torrent(t).hash
	added, err = client.Add(ctx, qbittorrent.AddRequest{URL: "magnet:?xt=urn:btih:" + magnet, Category: qbittorrent.Category, SavePath: savePath})
	if err != nil || added != magnet {
		t.Fatalf("magnet add = %q, %v", added, err)
	}
	t.Cleanup(func() { _ = daemon.client(t).Remove(context.Background(), magnet, false) })
	if got := find(qbittorrent.Category, magnet); got == nil || got.Private != nil || got.Status() != qbittorrent.Pending {
		t.Fatalf("magnet without metadata = %+v", got)
	}
}

func TestTransmissionDaemonLifecycle(t *testing.T) {
	daemon := openTransmissionDaemon(t)
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		torrent := daemon.torrent(t)
		hash := torrent.hash
		const indexerKey = "synthetic-qualification-key"
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>`)
			case "get":
				_, _ = w.Write(torrent.metainfo)
			default:
				fmt.Fprint(w, `<rss><channel></channel></rss>`)
			}
		}))
		defer provider.Close()

		config := indexerTestConfig(t)
		config.Database, config.DownloadDir = db, daemon.dir
		h := newAutograbHarnessFor(t, openTestApp(t, config))
		// The retention checks need a library hardlink; seeding imports try reflink first (IMP-049).
		linkImports(h.app)
		seeding := defaultSeedingSettings()
		seeding.Removal, seeding.SeedPollSeconds = gen.TorrentSeedingSettingsRemovalRemoveData, 1
		if _, err := h.app.ReplaceTorrentClient(t.Context(), gen.TorrentClientInput{Url: ptr(daemon.url), Mode: gen.Transmission,
			Username: &daemon.user, Secret: &daemon.secret, Seeding: &seeding}); err != nil {
			t.Fatal(err)
		}
		source, _, err := h.app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Synthetic Torznab", Driver: "torznab",
			BaseUrl: provider.URL, ApiKey: nullable.NewNullableWithValue(indexerKey)})
		if err != nil {
			t.Fatal(err)
		}
		h.indexer = source.Id.String()
		release := h.candidate(webAlpha, h.now)
		release.Release.Protocol = model.ProtocolTorrent
		release.Release.Download = provider.URL + "/api?t=get&id=synthetic"
		release.Release.Attributes = map[string]string{"minimumratio": "0", "minimumseedtime": "3"}
		result := h.run(grabdecision.SourceRss, h.now, release)
		if result.Grabbed == nil {
			t.Fatal("torrent release was not grabbed")
		}
		client := daemon.client(t)
		t.Cleanup(func() { _ = daemon.client(t).Remove(context.Background(), hash, false) })
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		lifecycle := &transmissionHarness{t: t, ctx: ctx, config: config, app: h.app, id: result.Grabbed.ID}
		lifecycle.start()
		lifecycle.waitPhase(download.PhaseDownloading, "torrent_pending")
		torrent.release()
		path := filepath.Join(h.app.downloadDir, qbittorrent.Category, lifecycle.id, "movie.mp4")
		lifecycle.waitPhase(download.PhaseImported, "")
		if detail := lifecycle.waitRetention(download.RetentionRemoved); detail != downloads.RetentionKeptLinked {
			t.Fatalf("retention detail = %q", detail)
		}
		row, err := h.app.store.Catalog.Download.Get(ctx, lifecycle.id)
		if err != nil || row.ClientID != hash || row.Private == nil || !*row.Private || row.TorrentObservation == nil || row.TorrentObservation.SeedingSeconds < 3 {
			t.Fatalf("finished download = %+v, %v", row, err)
		}
		if found, err := client.List(ctx, qbittorrent.Category, hash); err != nil || len(found) != 0 {
			t.Fatalf("torrent after removal = %+v, %v", found, err)
		}
		root, err := libraryroots.DefaultMovieRoot(ctx, h.app.store.Catalog)
		if err != nil {
			t.Fatal(err)
		}
		library := filepath.Join(root.Path, row.LibraryPath)
		assertSameFile(t, path, library)
		if data, err := os.ReadFile(library); err != nil || !bytes.Equal(data, torrent.payload) {
			t.Fatalf("library payload differs: %v", err)
		}
	})
}
