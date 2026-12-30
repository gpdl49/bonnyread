package tv

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const (
	RootHealthCheckID   = "tv_root"
	ClientHealthCheckID = "tv_download_client"
	ClientHealthSubject = "nzbfast:" + nzbfast.TVCategory
	// MarkerUnreadable is a marker that exists but cannot be opened, which
	// inspectRoot reports as a mismatch.
	MarkerUnreadable = "marker_unreadable"
)

var (
	_ health.Check = RootHealthCheck{}
	_ health.Check = ClientHealthCheck{}
)

// tvHealthRoot returns the TV root reserved at startup, or nil when TV is not
// configured. The checks are always registered, so issues left by an earlier
// configuration resolve.
func tvHealthRoot(ctx context.Context, db *store.Store) (*ent.RootFolder, error) {
	root, err := db.Catalog.RootFolder.Get(ctx, MonitoringRootID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return root, err
}

// RootHealthCheck verifies the TV root's marker on this node (DEP-070). Its issues
// hold the root ID and a reason, never the path or a marker value.
type RootHealthCheck struct {
	db      *store.Store
	inspect RootInspection
	// logged is the last reason written to the log, so that it records changes.
	logged *atomic.Value
}

func (RootHealthCheck) ID() string              { return RootHealthCheckID }
func (RootHealthCheck) Scope() health.Scope     { return health.ScopeNode }
func (RootHealthCheck) Triggers() []string      { return []string{"root_folder"} }
func (RootHealthCheck) Interval() time.Duration { return 5 * time.Minute }

func (check RootHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	root, err := tvHealthRoot(ctx, check.db)
	if root == nil || err != nil {
		return nil, err
	}
	reason := tvRootReason(root, check.inspect)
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

func tvRootReason(root *ent.RootFolder, inspect RootInspection) string {
	reason, _ := inspect(root)
	if reason != "marker_mismatch" {
		return string(reason)
	}
	dir, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return string(reason)
	}
	defer dir.Close()
	var pathErr *fs.PathError
	if errors.As(placement.VerifyMarker(dir, root.Marker), &pathErr) {
		return MarkerUnreadable
	}
	return string(reason)
}

// ClientHealthCheck verifies NZBFast for the TV category, as each TV submission
// does. The movie category belongs to health.DownloadClientCheck. A fault that
// both categories share is reported by both checks because it blocks both.
type ClientHealthCheck struct {
	db          *store.Store
	downloader  func() UsenetObserver
	downloadDir func() string
}

func (ClientHealthCheck) ID() string              { return ClientHealthCheckID }
func (ClientHealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (ClientHealthCheck) Triggers() []string      { return []string{"job"} }
func (ClientHealthCheck) Interval() time.Duration { return 2 * time.Minute }

func (check ClientHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	root, err := tvHealthRoot(ctx, check.db)
	if root == nil || err != nil {
		return nil, err
	}
	client, ok := check.downloader().(interface {
		UsenetClient
		CheckVersion(context.Context) error
	})
	if !ok {
		return nil, nil
	}
	issues, err := health.DownloadClientCheck{
		Name: "nzbfast", Probe: client.CheckVersion,
		Settings: func(ctx context.Context) error {
			return client.VerifyForCategory(ctx, nzbfast.TVCategory, check.downloadDir())
		},
	}.Run(ctx)
	for i := range issues {
		if issues[i].Code == health.CodeClientSettings {
			issues[i].Code = health.CodeTVClientSettings
		}
		issues[i].Subject = ClientHealthSubject
		issues[i].Args["category"] = nzbfast.TVCategory
	}
	return issues, err
}

func NewRootHealthCheck(db *store.Store, inspect RootInspection) RootHealthCheck {
	return RootHealthCheck{db: db, inspect: inspect, logged: new(atomic.Value)}
}

func NewClientHealthCheck(db *store.Store, downloader func() UsenetObserver, downloadDir func() string) ClientHealthCheck {
	return ClientHealthCheck{db: db, downloader: downloader, downloadDir: downloadDir}
}
