package torrentclients

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"

	dl "github.com/autobrr/go-deluge"
	qb "github.com/autobrr/go-qbittorrent"
	rt "github.com/autobrr/go-rtorrent"
	"github.com/autobrr/go-rtorrent/xmlrpc"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	tr "github.com/hekmon/transmissionrpc/v3"
)

const (
	user        = "synthetic-user"
	password    = "synthetic-password"
	webPassword = "deluge" // Stock password on a throwaway Deluge Web instance.
	category    = "d40"
	root        = "/downloads"
	attempt     = "00000000-0000-4000-8000-000000000040"
	dest        = root + "/" + attempt
)

type fixture struct {
	data []byte
	hash string
}

type operation struct {
	name string
	run  func(context.Context, fixture) error
}

type backend struct {
	probe   func(context.Context) error
	prepare func(context.Context) error
	add     func(context.Context, fixture) error
	present func(context.Context, fixture) (bool, error)
	remove  func(context.Context, fixture) error
	actions []operation
}

var errEvidence = errors.New("daemon state disagrees with expected state")

func qNative(endpoint string) (backend, error) {
	c, err := qbittorrent.New(qbittorrent.Config{URL: endpoint, Mode: qbittorrent.Cookie, User: user, Secret: password})
	if err != nil {
		return backend{}, err
	}
	return backend{
		probe:   func(ctx context.Context) error { _, err := c.Version(ctx); return err },
		prepare: func(ctx context.Context) error { return c.EnsureCategory(ctx, category) },
		add: func(ctx context.Context, f fixture) error {
			return c.Add(ctx, qbittorrent.AddRequest{File: f.data, Category: category, SavePath: dest})
		},
		present: func(ctx context.Context, f fixture) (bool, error) {
			rows, err := c.List(ctx, category, f.hash)
			return len(rows) == 1 && rows[0].SavePath == dest, err
		},
		remove: func(ctx context.Context, f fixture) error { return c.Remove(ctx, f.hash, false) },
		actions: []operation{
			{"space", func(ctx context.Context, f fixture) error { _, err := c.FreeSpace(ctx); return err }},
			{"stop", func(ctx context.Context, f fixture) error { return c.Stop(ctx, f.hash) }},
			{"trackers", func(ctx context.Context, f fixture) error { _, err := c.Trackers(ctx, f.hash); return err }},
			{"tags", func(ctx context.Context, f fixture) error {
				if err := c.AddTags(ctx, f.hash, []string{category}); err != nil {
					return err
				}
				return c.RemoveTags(ctx, f.hash, []string{category})
			}},
			{"files/skip", func(ctx context.Context, f fixture) error {
				files, err := c.Files(ctx, f.hash)
				if err != nil {
					return err
				}
				if len(files) != 2 {
					return errEvidence
				}
				return c.SkipFiles(ctx, f.hash, []int{files[1].Index})
			}},
			{"start", func(ctx context.Context, f fixture) error { return c.Start(ctx, f.hash) }},
			{"reannounce", func(ctx context.Context, f fixture) error { return c.Reannounce(ctx, f.hash) }},
		},
	}, nil
}

func qLibrary(endpoint string, httpClient *http.Client, logger *log.Logger, retries int) backend {
	c := qb.NewClient(qb.Config{Host: endpoint, Username: user, Password: password, Log: logger, RetryAttempts: retries})
	if httpClient != nil {
		c.WithHTTPClient(httpClient)
	}
	return backend{
		probe:   func(ctx context.Context) error { _, err := c.GetWebAPIVersionCtx(ctx); return err },
		prepare: func(ctx context.Context) error { return c.CreateCategoryCtx(ctx, category, "") },
		add: func(ctx context.Context, f fixture) error {
			_, err := c.AddTorrentFromMemoryCtx(ctx, f.data, map[string]string{
				"savepath": dest, "category": category, "autoTMM": "false", "contentLayout": "Original",
				"paused": "false", "stopped": "false",
			})
			return err
		},
		present: func(ctx context.Context, f fixture) (bool, error) {
			rows, err := c.GetTorrentsCtx(ctx, qb.TorrentFilterOptions{Category: category, Hashes: []string{f.hash}})
			return len(rows) == 1 && rows[0].SavePath == dest, err
		},
		remove: func(ctx context.Context, f fixture) error { return c.DeleteTorrentsCtx(ctx, []string{f.hash}, false) },
		actions: []operation{
			{"space", func(ctx context.Context, f fixture) error {
				if _, err := c.GetDefaultSavePathCtx(ctx); err != nil {
					return err
				}
				_, err := c.GetFreeSpaceOnDiskCtx(ctx)
				return err
			}},
			{"stop", func(ctx context.Context, f fixture) error { return c.StopCtx(ctx, []string{f.hash}) }},
			{"trackers", func(ctx context.Context, f fixture) error { _, err := c.GetTorrentTrackersCtx(ctx, f.hash); return err }},
			{"tags", func(ctx context.Context, f fixture) error {
				if err := c.AddTagsCtx(ctx, []string{f.hash}, category); err != nil {
					return err
				}
				return c.RemoveTagsCtx(ctx, []string{f.hash}, category)
			}},
			{"files/skip", func(ctx context.Context, f fixture) error {
				files, err := c.GetFilesInformationCtx(ctx, f.hash)
				if err != nil {
					return err
				}
				if len(*files) != 2 {
					return errEvidence
				}
				return c.SetFilePriorityCtx(ctx, f.hash, "1", 0)
			}},
			{"start", func(ctx context.Context, f fixture) error { return c.StartCtx(ctx, []string{f.hash}) }},
			{"reannounce", func(ctx context.Context, f fixture) error { return c.ReAnnounceTorrentsCtx(ctx, []string{f.hash}) }},
		},
	}
}

func tNative(endpoint string) (backend, error) {
	c, err := transmission.New(transmission.Config{URL: endpoint, User: user, Secret: password})
	if err != nil {
		return backend{}, err
	}
	return backend{
		probe: c.Health,
		add: func(ctx context.Context, f fixture) error {
			result, err := c.Add(ctx, transmission.AddRequest{File: f.data, Category: category, SavePath: dest, Paused: true})
			if err == nil && (result.Duplicate || result.Hash != f.hash) {
				return errEvidence
			}
			return err
		},
		present: func(ctx context.Context, f fixture) (bool, error) {
			rows, err := c.List(ctx, category, f.hash)
			return len(rows) == 1 && rows[0].SavePath == dest, err
		},
		remove: func(ctx context.Context, f fixture) error { return c.Remove(ctx, f.hash, false) },
		actions: []operation{
			{"space", func(ctx context.Context, f fixture) error { _, err := c.FreeSpace(ctx); return err }},
			{"alternative speed", func(ctx context.Context, f fixture) error { _, err := c.AltSpeedActive(ctx); return err }},
			{"files/skip", func(ctx context.Context, f fixture) error {
				files, err := c.Files(ctx, f.hash)
				if err != nil {
					return err
				}
				if len(files) != 2 {
					return errEvidence
				}
				return c.Skip(ctx, f.hash, []int{1})
			}},
			{"labels", func(ctx context.Context, f fixture) error {
				return c.SetLabels(ctx, f.hash, []string{category, "synthetic"})
			}},
			{"start", func(ctx context.Context, f fixture) error { return c.Start(ctx, f.hash) }},
			{"reannounce", func(ctx context.Context, f fixture) error { return c.Reannounce(ctx, f.hash) }},
			{"stop", func(ctx context.Context, f fixture) error { return c.Stop(ctx, f.hash) }},
		},
	}, nil
}

func tLibrary(endpoint string, httpClient *http.Client) (backend, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return backend{}, err
	}
	u.User = url.UserPassword(user, password)
	c, err := tr.New(u, &tr.Config{CustomClient: httpClient})
	if err != nil {
		return backend{}, err
	}
	return backend{
		probe: func(ctx context.Context) error {
			_, version, _, err := c.RPCVersion(ctx)
			if err == nil && version != 17 {
				return errEvidence
			}
			return err
		},
		add: func(ctx context.Context, f fixture) error {
			row, err := c.TorrentAdd(ctx, tr.TorrentAddPayload{MetaInfo: new(base64.StdEncoding.EncodeToString(f.data)), DownloadDir: new(dest), Labels: []string{category}, Paused: new(true)})
			if err == nil && (row.HashString == nil || *row.HashString != f.hash) {
				return errEvidence
			}
			return err
		},
		present: func(ctx context.Context, f fixture) (bool, error) {
			rows, err := c.TorrentGetHashes(ctx, []string{"downloadDir", "labels"}, []string{f.hash})
			return len(rows) == 1 && rows[0].DownloadDir != nil && *rows[0].DownloadDir == dest, err
		},
		remove: func(ctx context.Context, f fixture) error {
			rows, err := c.TorrentGetHashes(ctx, []string{"id"}, []string{f.hash})
			if err != nil || len(rows) == 0 {
				return err
			}
			if rows[0].ID == nil {
				return errEvidence
			}
			return c.TorrentRemove(ctx, tr.TorrentRemovePayload{IDs: []int64{*rows[0].ID}})
		},
		actions: []operation{
			{"space", func(ctx context.Context, f fixture) error {
				settings, err := c.SessionArgumentsGet(ctx, []string{"download-dir"})
				if err != nil {
					return err
				}
				if settings.DownloadDir == nil {
					return errEvidence
				}
				_, _, err = c.FreeSpace(ctx, *settings.DownloadDir)
				return err
			}},
			{"alternative speed", func(ctx context.Context, f fixture) error {
				_, err := c.SessionArgumentsGet(ctx, []string{"alt-speed-enabled"})
				return err
			}},
			{"files/skip", func(ctx context.Context, f fixture) error {
				rows, err := c.TorrentGetHashes(ctx, []string{"id", "files", "wanted"}, []string{f.hash})
				if err != nil {
					return err
				}
				if len(rows) != 1 || rows[0].ID == nil || len(rows[0].Files) != 2 {
					return errEvidence
				}
				return c.TorrentSet(ctx, tr.TorrentSetPayload{IDs: []int64{*rows[0].ID}, FilesUnwanted: []int64{1}})
			}},
			{"labels", func(ctx context.Context, f fixture) error {
				rows, err := c.TorrentGetHashes(ctx, []string{"id"}, []string{f.hash})
				if err != nil {
					return err
				}
				if len(rows) != 1 || rows[0].ID == nil {
					return errEvidence
				}
				return c.TorrentSet(ctx, tr.TorrentSetPayload{IDs: []int64{*rows[0].ID}, Labels: []string{category, "synthetic"}})
			}},
			{"start", func(ctx context.Context, f fixture) error { return c.TorrentStartHashes(ctx, []string{f.hash}) }},
			{"reannounce", func(ctx context.Context, f fixture) error { return c.TorrentReannounceHashes(ctx, []string{f.hash}) }},
			{"stop", func(ctx context.Context, f fixture) error { return c.TorrentStopHashes(ctx, []string{f.hash}) }},
		},
	}, nil
}

func dNative(endpoint string) (backend, error) {
	c, err := deluge.New(endpoint)
	if err != nil {
		return backend{}, err
	}
	var s *deluge.Session
	return backend{
		probe: func(ctx context.Context) error {
			var err error
			s, err = c.Login(ctx, webPassword)
			if err != nil {
				return err
			}
			return s.Health(ctx)
		},
		add: func(ctx context.Context, f fixture) error {
			_, err := s.AddFileTo(ctx, f.data, dest)
			return err
		},
		present: func(ctx context.Context, f fixture) (bool, error) {
			result, err := s.Lookup(ctx, f.hash)
			if errors.Is(err, deluge.ErrNotFound) {
				return false, nil
			}
			return result.SavePath == dest, err
		},
		remove: func(ctx context.Context, f fixture) error { return s.Remove(ctx, f.hash, false) },
		actions: []operation{
			{"space", func(ctx context.Context, f fixture) error { _, _, err := s.FreeSpace(ctx); return err }},
			{"list", func(ctx context.Context, f fixture) error { _, err := s.Statuses(ctx, f.hash); return err }},
			{"stop", func(ctx context.Context, f fixture) error { return s.Pause(ctx, f.hash) }},
			{"files/skip", func(ctx context.Context, f fixture) error {
				files, err := s.Files(ctx, f.hash)
				if err != nil {
					return err
				}
				if len(files) != 2 {
					return errEvidence
				}
				return s.SkipFiles(ctx, f.hash, []int{1})
			}},
			{"start", func(ctx context.Context, f fixture) error { return s.Resume(ctx, f.hash) }},
			{"reannounce", func(ctx context.Context, f fixture) error { return s.Reannounce(ctx, f.hash) }},
		},
	}, nil
}

func dLibrary(port uint, logger *log.Logger) backend {
	c := dl.NewV2(dl.Settings{Hostname: "127.0.0.1", Port: port, Login: user, Password: password, Logger: logger})
	return backend{
		probe: func(ctx context.Context) error {
			if err := c.Connect(ctx); err != nil {
				return err
			}
			_, err := c.DaemonVersion(ctx)
			return err
		},
		add: func(ctx context.Context, f fixture) error {
			_, err := c.AddTorrentFile(ctx, "d40.torrent", base64.StdEncoding.EncodeToString(f.data), &dl.Options{DownloadLocation: new(dest), AddPaused: new(false)})
			return err
		},
		present: func(ctx context.Context, f fixture) (bool, error) {
			rows, err := c.TorrentsStatus(ctx, "", []string{f.hash})
			row := rows[f.hash]
			return row != nil && row.DownloadLocation == dest, err
		},
		remove: func(ctx context.Context, f fixture) error { _, err := c.RemoveTorrent(ctx, f.hash, false); return err },
		actions: []operation{
			{"space", func(ctx context.Context, f fixture) error { _, err := c.GetFreeSpace(ctx, dest); return err }},
			{"stop", func(ctx context.Context, f fixture) error { return c.PauseTorrents(ctx, f.hash) }},
			{"files", func(ctx context.Context, f fixture) error {
				row, err := c.TorrentStatus(ctx, f.hash)
				if err == nil && len(row.Files) != 2 {
					return errEvidence
				}
				return err
			}},
			{"start", func(ctx context.Context, f fixture) error { return c.ResumeTorrents(ctx, f.hash) }},
			{"reannounce", func(ctx context.Context, f fixture) error { return c.ForceReannounce(ctx, []string{f.hash}) }},
		},
	}
}

var errEmptyPausedBase = errors.New("empty paused rTorrent base path")

func rNative(endpoint string) (backend, error) {
	c, err := rtorrent.New(endpoint, "", "")
	if err != nil {
		return backend{}, err
	}
	return backend{
		probe: c.Negotiate,
		add:   func(ctx context.Context, f fixture) error { return c.AddFilePaused(ctx, f.data, f.hash, root, attempt) },
		present: func(ctx context.Context, f fixture) (bool, error) {
			row, err := c.Status(ctx, f.hash)
			if errors.Is(err, rtorrent.ErrNotFound) {
				return false, nil
			}
			return row.Hash == f.hash && row.SavePath == dest, err
		},
		remove: func(ctx context.Context, f fixture) error { return c.Erase(ctx, f.hash) },
		actions: []operation{
			{"space", func(ctx context.Context, f fixture) error { _, _, err := c.FreeSpace(ctx, root); return err }},
			{"observe", func(ctx context.Context, f fixture) error {
				_, err := c.Observe(ctx, f.hash)
				if errors.Is(err, rtorrent.ErrResponse) {
					rpc := xmlrpc.NewClient(xmlrpc.Config{Addr: endpoint})
					raw, probeErr := rpc.Call(ctx, "d.base_path", strings.ToUpper(f.hash))
					params, ok := raw.([]any)
					if probeErr == nil && ok && len(params) == 1 && params[0] == "" {
						return errEmptyPausedBase
					}
				}
				return err
			}},
			{"list", func(ctx context.Context, f fixture) error {
				hashes, err := c.Hashes(ctx)
				if err == nil && !slices.Contains(hashes, f.hash) {
					return errEvidence
				}
				return err
			}},
			{"files/skip", func(ctx context.Context, f fixture) error {
				files, err := c.Files(ctx, f.hash)
				if err != nil {
					return err
				}
				if len(files) != 2 {
					return errEvidence
				}
				return c.SkipFiles(ctx, f.hash, []int{1})
			}},
			{"start", func(ctx context.Context, f fixture) error { return c.Start(ctx, f.hash) }},
			{"reannounce", func(ctx context.Context, f fixture) error { return c.Reannounce(ctx, f.hash) }},
			{"stop", func(ctx context.Context, f fixture) error { return c.Stop(ctx, f.hash) }},
		},
	}, nil
}

func rLibrary(endpoint string, httpClient *http.Client) backend {
	c := rt.NewClient(rt.Config{Addr: endpoint})
	if httpClient != nil {
		c.WithHTTPClient(httpClient)
	}
	rpc := xmlrpc.NewClient(xmlrpc.Config{Addr: endpoint, Client: httpClient})
	return backend{
		probe: func(ctx context.Context) error { _, err := rpc.Call(ctx, "system.client_version"); return err },
		add: func(ctx context.Context, f fixture) error {
			return c.AddTorrentStopped(ctx, f.data, rt.Field("d.directory_base").SetValue(dest), rt.DLabel.SetValue(category))
		},
		present: func(ctx context.Context, f fixture) (bool, error) {
			rows, err := c.GetTorrents(ctx, rt.ViewMain)
			for _, row := range rows {
				if strings.EqualFold(row.Hash, f.hash) {
					directory, err := rpc.Call(ctx, "d.directory_base", row.Hash)
					values, ok := directory.([]any)
					return ok && len(values) == 1 && values[0] == dest, err
				}
			}
			return false, err
		},
		remove: func(ctx context.Context, f fixture) error {
			return c.Delete(ctx, rt.Torrent{Hash: strings.ToUpper(f.hash)})
		},
		actions: []operation{
			{"status", func(ctx context.Context, f fixture) error {
				_, err := c.GetStatus(ctx, rt.Torrent{Hash: strings.ToUpper(f.hash)})
				return err
			}},
			{"files", func(ctx context.Context, f fixture) error {
				files, err := c.GetFiles(ctx, rt.Torrent{Hash: strings.ToUpper(f.hash)})
				if err == nil && len(files) != 2 {
					return errEvidence
				}
				return err
			}},
			{"start", func(ctx context.Context, f fixture) error {
				return c.StartTorrent(ctx, rt.Torrent{Hash: strings.ToUpper(f.hash)})
			}},
			{"stop", func(ctx context.Context, f fixture) error {
				return c.StopTorrent(ctx, rt.Torrent{Hash: strings.ToUpper(f.hash)})
			}},
		},
	}
}
