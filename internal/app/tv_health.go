package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const (
	tvRootHealthCheckID   = "tv_root"
	tvClientHealthCheckID = "tv_download_client"
	tvClientHealthSubject = "nzbfast:" + nzbfast.TVCategory
	// tvMarkerUnreadable is a marker that exists but cannot be opened, which
	// inspectRoot reports as a mismatch.
	tvMarkerUnreadable = "marker_unreadable"
)

var (
	_ health.Check = tvRootCheck{}
	_ health.Check = tvClientCheck{}
)

// tvHealthRoot returns the TV root reserved at startup, or nil when TV is not
// configured. The checks are always registered, so issues left by an earlier
// configuration resolve.
func (app *App) tvHealthRoot(ctx context.Context) (*ent.RootFolder, error) {
	root, err := app.store.Catalog.RootFolder.Get(ctx, tvMonitoringRootID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return root, err
}

// tvRootCheck verifies the TV root's marker on this node (DEP-070). Its issues
// hold the root ID and a reason, never the path or a marker value.
type tvRootCheck struct {
	app *App
	// logged is the last reason written to the log, so that it records changes.
	logged *atomic.Value
}

func (tvRootCheck) ID() string              { return tvRootHealthCheckID }
func (tvRootCheck) Scope() health.Scope     { return health.ScopeNode }
func (tvRootCheck) Triggers() []string      { return []string{"root_folder"} }
func (tvRootCheck) Interval() time.Duration { return 5 * time.Minute }

func (check tvRootCheck) Run(ctx context.Context) ([]health.Issue, error) {
	root, err := check.app.tvHealthRoot(ctx)
	if root == nil || err != nil {
		return nil, err
	}
	reason := tvRootReason(root)
	if previous, _ := check.logged.Swap(reason).(string); reason != previous {
		if reason == "" {
			slog.InfoContext(ctx, "Library root available again", "root_id", root.ID)
		} else {
			slog.WarnContext(ctx, "Library root unavailable", "code", health.CodeRootUnavailable, "root_id", root.ID, "reason", reason)
		}
	}
	if reason == "" {
		return nil, nil
	}
	return []health.Issue{{Code: health.CodeRootUnavailable, Severity: health.SeverityError, Subject: "root_folder:" + root.ID,
		Args: map[string]any{"rootId": root.ID, "mediaKind": string(root.MediaKind), "reason": reason}}}, nil
}

func tvRootReason(root *ent.RootFolder) string {
	reason, _ := inspectRoot(root)
	if reason != gen.MarkerMismatch {
		return string(reason)
	}
	dir, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return string(reason)
	}
	defer dir.Close()
	var pathErr *fs.PathError
	if errors.As(placement.VerifyMarker(dir, root.Marker), &pathErr) {
		return tvMarkerUnreadable
	}
	return string(reason)
}

// tvClientCheck verifies NZBFast for the TV category, as each TV submission
// does. The movie category belongs to health.DownloadClientCheck. A fault that
// both categories share is reported by both checks because it blocks both.
type tvClientCheck struct{ app *App }

func (tvClientCheck) ID() string              { return tvClientHealthCheckID }
func (tvClientCheck) Scope() health.Scope     { return health.ScopeCluster }
func (tvClientCheck) Triggers() []string      { return []string{"job"} }
func (tvClientCheck) Interval() time.Duration { return 2 * time.Minute }

func (check tvClientCheck) Run(ctx context.Context) ([]health.Issue, error) {
	root, err := check.app.tvHealthRoot(ctx)
	if root == nil || err != nil {
		return nil, err
	}
	client, ok := check.app.downloader.(interface {
		tvDownloader
		CheckVersion(context.Context) error
	})
	if !ok {
		return nil, nil
	}
	issues, err := health.DownloadClientCheck{
		Name: "nzbfast", Probe: client.CheckVersion,
		Settings: func(ctx context.Context) error {
			return client.VerifyForCategory(ctx, nzbfast.TVCategory, check.app.downloadDir)
		},
	}.Run(ctx)
	for i := range issues {
		if issues[i].Code == health.CodeClientSettings {
			issues[i].Code = health.CodeTVClientSettings
		}
		issues[i].Subject = tvClientHealthSubject
		issues[i].Args["category"] = nzbfast.TVCategory
	}
	return issues, err
}
