package qbittorrent_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
)

func TestWebAPI(t *testing.T) {
	for _, mode := range []qbittorrent.AuthMode{qbittorrent.Cookie, qbittorrent.Bearer, qbittorrent.Qui} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			fake := qbtest.New(root, mode)
			defer fake.Close()
			client, err := qbittorrent.New(fake.Config())
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			if version, err := client.Version(ctx); err != nil || version != "2.14.1" {
				t.Fatalf("WebAPI version = %q (%v)", version, err)
			}
			if err := client.EnsureCategory(ctx, qbittorrent.Category); err != nil {
				t.Fatal(err)
			}
			if mode == qbittorrent.Cookie {
				fake.Expire()
				if version, err := client.Version(ctx); err != nil || version != "2.14.1" {
					t.Fatalf("read with expired cookie: version = %q (%v)", version, err)
				}
			}
			for _, input := range []qbittorrent.AddRequest{
				{URL: "magnet:?xt=urn:btih:" + qbtest.Hash},
				{URL: "https://fixture.invalid/movie.torrent"},
				{File: []byte("d4:infodee")},
			} {
				input.Category, input.SavePath = qbittorrent.Category, filepath.Join(root, "unique")
				if err := client.Add(ctx, input); err != nil {
					t.Fatal(err)
				}
				add := fake.LastAdd()
				if add.URL != input.URL || add.File != string(input.File) || add.Category != input.Category || add.SavePath != input.SavePath || add.Automatic != "false" {
					t.Fatalf("add arguments = %+v", add)
				}
			}
			for _, expected := range []struct {
				state     string
				progress  float64
				remaining int64
				want      qbittorrent.Status
			}{
				{"metaDL", 0, 100, qbittorrent.Pending}, {"checkingUP", 1, 0, qbittorrent.Checking},
				{"moving", 1, 0, qbittorrent.Checking}, {"stalledUP", 1, 1, qbittorrent.Pending},
				{"pausedUP", 1, 0, qbittorrent.Complete}, {"stoppedUP", 1, 0, qbittorrent.Complete},
				{"missingFiles", 1, 0, qbittorrent.Failed}, {"uploading", 1, 0, qbittorrent.Complete},
			} {
				fake.SetState(expected.state, expected.progress, expected.remaining)
				items, err := client.List(ctx, qbittorrent.Category, qbtest.Hash)
				if err != nil || len(items) != 1 || items[0].Status() != expected.want {
					t.Fatalf("%s: items = %+v (%v), want %s", expected.state, items, err, expected.want)
				}
			}
			if space, err := client.FreeSpace(ctx); err != nil || space.Available == nil || *space.Available != 987654321 || space.DefaultSavePath != root {
				t.Fatalf("space = %+v (%v)", space, err)
			}
			if err := client.Remove(ctx, qbtest.Hash, false); err != nil {
				t.Fatal(err)
			}
			if logins, adds, deletes := fake.Counts(); adds != 3 || deletes != 1 ||
				(mode == qbittorrent.Cookie && logins != 2) || (mode != qbittorrent.Cookie && logins != 0) {
				t.Fatalf("login/add/delete counts = %d/%d/%d", logins, adds, deletes)
			}
		})
	}
}

func TestAuthenticationFailureDoesNotEchoCredentials(t *testing.T) {
	fake := qbtest.New(t.TempDir(), qbittorrent.Cookie)
	defer fake.Close()
	config := fake.Config()
	config.Secret = "invalid-password"
	client, err := qbittorrent.New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	if _, err := client.Version(t.Context()); !errors.Is(err, qbittorrent.ErrAuth) ||
		strings.Contains(err.Error(), config.Secret) || strings.Contains(err.Error(), fake.Secret) {
		t.Fatalf("unsafe authentication error: %v", err)
	}
}

func TestSeedingFieldsAndDataRemoval(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	fake := qbtest.New(root, qbittorrent.Bearer)
	defer fake.Close()
	client, err := qbittorrent.New(fake.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	private := true
	fake.SetPrivate(&private)
	save := filepath.Join(root, qbittorrent.Category, "marker")
	if err := client.Add(ctx, qbittorrent.AddRequest{URL: "magnet:?xt=urn:btih:" + qbtest.Hash, Category: qbittorrent.Category, SavePath: save}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(save, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(save, "movie.mp4"), []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	fake.SetState("uploading", 1, 0)
	fake.SetSeeding(1.25, 3600)
	fake.SetDownloaded(1 << 20)
	items, err := client.List(ctx, qbittorrent.Category, qbtest.Hash)
	if err != nil || len(items) != 1 {
		t.Fatal(err)
	}
	got := items[0]
	if got.Private == nil || !*got.Private || got.Ratio != 1.25 || got.SeedingTime != 3600 || got.Downloaded != 1<<20 {
		t.Fatalf("seeding fields = %+v", got)
	}
	for state, want := range map[string]struct {
		active  bool
		problem string
	}{
		"downloading": {true, ""}, "stalledDL": {true, ""}, "metaDL": {true, ""}, "forcedDL": {true, ""},
		"pausedDL": {false, ""}, "stoppedDL": {false, ""}, "queuedDL": {false, ""}, "checkingDL": {false, ""},
		"error": {false, "torrent_error"}, "missingFiles": {false, "missing_files"},
	} {
		torrent := qbittorrent.Torrent{State: state}
		if torrent.Active() != want.active || torrent.Problem() != want.problem {
			t.Errorf("%s: active=%v problem=%q", state, torrent.Active(), torrent.Problem())
		}
	}
	if err := client.Remove(ctx, qbtest.Hash, true); err != nil {
		t.Fatal(err)
	}
	if fake.Present() || fake.DataDeletes() != 1 {
		t.Fatal("data removal did not reach the client")
	}
	if _, err := os.Stat(filepath.Join(save, "movie.mp4")); !os.IsNotExist(err) {
		t.Fatalf("payload still exists: %v", err)
	}
	if err := client.Remove(ctx, "not-a-hash", true); !errors.Is(err, qbittorrent.ErrConfig) {
		t.Fatalf("invalid hash = %v", err)
	}
}
