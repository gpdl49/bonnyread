// Package app implements the first-live movie workflow and HTTP backend.
package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/settingspreview"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	backupservice "github.com/gpdl49/bonnyread/internal/platform/backup/service"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	pluginservice "github.com/gpdl49/bonnyread/internal/platform/plugins/service"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const (
	Slot                = movie.Slot
	IndexerID           = downloads.FixtureIndexerID
	BuildVersion        = "0.2.0"
	MinClientAPIVersion = "0.1.0"
)

type Config struct {
	Database      store.DatabaseConfig
	StateDir      string
	DownloadDir   string
	LibraryDir    string
	TVLibraryDir  string
	AdoptionRoots []string
	IndexerOrigin string
	IndexerKey    string
	NZBFastOrigin string
	NZBFastKey    string
	// DownloadUnresolvedAfter is the alert threshold for unresolved NZBFast
	// work and pending client cleanup. Zero uses the one-hour default.
	DownloadUnresolvedAfter time.Duration
	// NZBFastKeepCompleted and NZBFastKeepFailed turn off the DLD-104 removal
	// of NZBFast items after an import or a failure. Items are removed by
	// default (remove_completed, remove_failed).
	NZBFastKeepCompleted, NZBFastKeepFailed bool
	OwnerName                               string
	OwnerPasswordFile                       string
	PasswordHash                            identity.PasswordHashConfig
	LocalPairing                            bool
	// SetupURLLog prints the first-Owner setup URL to standard output while
	// no Owner exists and no bootstrap owner is configured (API-100).
	SetupURLLog bool
	// BootstrapOwnerOIDCGroup makes members of this group Owner at their
	// first OIDC sign-in while no Owner exists (API-101).
	BootstrapOwnerOIDCGroup string
	// OIDCSeed providers are created at start when their slug is absent
	// (DEP-064).
	OIDCSeed []identity.OIDCSeed
	// TrustedProxies are the BONNYREAD_TRUSTED_PROXIES CIDRs whose X-Forwarded-For
	// and forward-auth headers are honoured (DEP-061, IAM-046).
	TrustedProxies []netip.Prefix
	// OIDCHTTPClient replaces the providers' HTTP client. Test-only.
	OIDCHTTPClient *http.Client
	// PlexTVOrigin replaces https://plex.tv for media-server sign-in.
	// Test-only: there is no environment variable for it.
	PlexTVOrigin  string
	RadarrPreview SettingsPreviewSource
	SonarrPreview SettingsPreviewSource
	// TVDBOrigin replaces TheTVDB's production origin. Test-only: the e2e
	// suite points it at a fake (BONNYREAD_TVDB_ORIGIN).
	TVDBOrigin string
	// TMDbOrigin replaces TMDb's production origin. Test-only, like
	// TVDBOrigin (BONNYREAD_TMDB_ORIGIN).
	TMDbOrigin string
	// NodeID labels node-scoped health issues.
	NodeID string
	// BackupMaxAge enables the backup-age health check for archives in
	// BackupDir (default <state>/backups).
	BackupDir            string
	BackupMaxAge         time.Duration
	BackupInterval       time.Duration
	BackupPassphrase     string
	BackupUploadMaxBytes int64
	// ListenAddress and PublicOrigin decide whether the server is
	// loopback-only (IAM-024). Empty values mean the 127.0.0.1 defaults.
	ListenAddress  string
	PublicOrigin   string
	MountPath      string
	DisableScripts bool
	// PluginsAllow is PLUGINS_ALLOW: none, signed (default) or any (PLT-145).
	PluginsAllow string
	// PluginMaxMemoryMiB caps plug-in memory requests; zero is 256 (PLT-149).
	PluginMaxMemoryMiB uint32
	// AuditRetentionDays defaults to 180 and may not be below 7 (IAM-092).
	AuditRetentionDays int
	// Roles are this node's roles (ARC-029); empty means api and worker.
	Roles []string
	// Tools replaces native tool detection (tests).
	Tools map[string]string
	// BlackholeOwner overrides this node's torrent blackhole identity
	// (BONNYREAD_BLACKHOLE_NODE_ID, BONNYREAD_BLACKHOLE_NAMESPACE_ID). When it
	// is unset, the identity derives from the node registry ID and a
	// namespace kept in the state directory (node.BlackholeOwner).
	BlackholeOwner model.BlackholeOwner
	// ProfileDatabaseDefaults creates the Local profile database and links
	// Dictionarry on first boot (07-profiles PRF-014 to PRF-016). The
	// binary enables it unless BONNYREAD_PROFILE_DEFAULTS=false.
	ProfileDatabaseDefaults bool
}

type App struct {
	releaseParser releaseparser.Engine
	backups       *backupservice.Service
	nodeID        string // Config.NodeID, or "local"
	store         *store.Store
	managed       *managed.Service

	downloader      downloader
	nzbfastTarget   string
	keepCompleted   bool
	keepFailed      bool
	downloadJobs    *downloads.Jobs
	networkHealth   *health.NetworkCheck
	clientSnapshots downloads.ClientSnapshots // each download client's last listing size
	torrent         torrenttransport.Clients
	files           mediaRoots
	downloadDir     string
	blackholeOwner  model.BlackholeOwner
	stateDir        string
	rootMu          libraryroots.State
	server          *ent.Server
	settingsPreview settingspreview.Sources
	observability   *observability
	integrity       *store.Integrity
	housekeeping    *housekeeping.Service
	notifications   *notify.Service
	plugins         *pluginservice.Service
	outbound        *settings.Service
	profiles        *profiles.Service
	pcdRepo         *pcdstore.Repository
	// Identity settings (auth*.go, audit.go).
	loopbackOnly       bool
	lan                identity.LANController // main listener (lan_access.go); nil in tests
	localHTTPURL       string
	setupURLs          setupState // auth_bootstrap.go
	auditRetentionDays int
	auditTransact      identity.AuditTransaction
	requests           *requestpolicy.Service
	requestBackend     *requestapi.ServiceBackend

	credentials *identity.Service
	federation  *identity.Federation
	localSignIn *identity.LocalSignIn

	scans           *scanning.Service
	metadataSources *sources.Sources
	tailer          *store.ChangeTailer
	events          *httpapi.StoreEventLog
	node            *node.Service

	draining atomic.Bool
	started  atomic.Bool

	registrar *registry.Registrar
	scheduler *schedule.Scheduler
}

type downloader interface {
	Verify(context.Context, string) error
	Add(context.Context, string, []byte) (nzbfast.AddReceipt, error)
	Observe(context.Context, string, string) (nzbfast.Observation, error)
}

type mediaRoots interface {
	Close() error
	DownloadDir(storage, category, marker string) (string, error)
	DownloadFile(string) (string, error)
	Inspect(context.Context, string) (placement.Fingerprint, error)
	Commit(context.Context, placement.Effect) (placement.Transfer, error)
	ReleaseSource(placement.Effect) error
	WalkDownload(string, fs.WalkDirFunc) error
	OpenPackLibrary(string, uuid.UUID) (*os.Root, error)
}

func Open(ctx context.Context, config Config) (*App, error) {
	if config.Database.IsPostgres() && config.NodeID == "" {
		id, err := node.DefaultID(config.StateDir)
		if err != nil {
			return nil, err
		}
		config.NodeID = id
	}
	downloads, err := defaultDownloadDir(config)
	if err != nil {
		return nil, err
	}
	config.DownloadDir = downloads
	if err := libraryroots.ValidateConfiguredAdoption(ctx, rootBootstrapConfig(config)); err != nil {
		return nil, err
	}
	backupConfig, err := prepareBackups(ctx, config)
	if err != nil {
		return nil, err
	}
	// PLT-112: swap a staged restore in before the database is opened; the
	// restored database then migrates (with DEP-093 protection) as usual.
	if !config.Database.IsPostgres() {
		restored, err := backup.ApplyPendingRestore(ctx, config.StateDir, time.Now())
		if err != nil {
			return nil, fmt.Errorf("apply staged restore: %w", err)
		}
		if restored != nil {
			slog.Info("Applied staged restore", "schema", restored.Manifest.SchemaVersion,
				"created_at", restored.Manifest.CreatedAt, "pre_restore", restored.PreRestore)
		}
	}
	db, err := store.OpenConfigured(ctx, config.StateDir, config.Database, backupConfig.StoreOptions())
	if err != nil {
		return nil, err
	}
	app := &App{releaseParser: arr.Engine{}, store: db, nodeID: cmp.Or(config.NodeID, "local")}
	app.auditTransact = identity.NewAuditTransaction(db, httpapi.AuditMetadata)
	app.outbound = settings.New(db, app.nodeID)
	app.setupManagedIndexers()
	app.setupSearchQueue()
	app.backups = backupservice.New(backupConfig, db, func() string { return app.stateDir }, func(ctx context.Context, path string) error {
		app.rootMu.RLock()
		defer app.rootMu.RUnlock()
		return app.rootMu.Adoption().CheckWrite(ctx, path)
	})
	app.pcdRepo = pcdstore.New(db, app.profileFormatFacts)
	app.profiles = app.newProfileService(config.ProfileDatabaseDefaults)
	var quickCheck func(context.Context) error
	if !db.IsPostgres() {
		quickCheck = func(ctx context.Context) error { return backup.QuickCheck(ctx, db.State.DB) }
	}
	if app.integrity, err = store.NewIntegrity(ctx, config.StateDir, quickCheck); err != nil {
		_ = app.Close()
		return nil, fmt.Errorf("check state after unclean shutdown: %w", err)
	}
	if err := db.Bootstrap(ctx, func() error { return app.setup(ctx, config) }); err != nil {
		_ = app.Close()
		return nil, err
	}
	if err := app.checkTVLibraryPath(ctx, config.TVLibraryDir); err != nil {
		_ = app.Close()
		return nil, fmt.Errorf("configure TV library: %w", err)
	}
	return app, nil
}

func (app *App) setup(ctx context.Context, config Config) error {
	if err := app.setupSettingsPreview(config); err != nil {
		return err
	}
	// Assign only on success: a nil *placement.Roots in the interface field
	// would not compare equal to nil.
	files, err := placement.OpenDownloads(config.DownloadDir)
	if err != nil {
		return err
	}
	app.files = files
	app.blackholeOwner = config.BlackholeOwner
	if !app.blackholeOwner.Valid() {
		if app.blackholeOwner, err = node.BlackholeOwner(config.StateDir, app.nodeID); err != nil {
			return err
		}
	}
	app.downloadDir, err = filepath.EvalSymlinks(config.DownloadDir)
	if err != nil {
		return err
	}
	app.stateDir, err = filepath.EvalSymlinks(config.StateDir)
	if err != nil {
		return err
	}
	app.stateDir, err = filepath.Abs(app.stateDir)
	if err != nil {
		return err
	}
	if err := app.setupRootFolders(ctx, config); err != nil {
		return err
	}
	if err := app.setupUpstreams(config); err != nil {
		return err
	}
	if err := app.setupMetadata(ctx, config); err != nil {
		return err
	}
	if err := app.setupIdentity(config); err != nil {
		return err
	}
	app.setupRequests()
	if err := app.requests.SeedAvailabilityNotices(ctx); err != nil {
		return fmt.Errorf("seed request availability notices: %w", err)
	}
	if err := app.credentials.RecoverSanitisedOwner(ctx, config.OwnerName, config.OwnerPasswordFile); err != nil {
		return err
	}
	if err := app.setupOwner(ctx, config.OwnerName, config.OwnerPasswordFile); err != nil {
		return err
	}
	if err := app.federation.SeedOIDC(ctx, config.OIDCSeed); err != nil {
		return err
	}
	if err := app.federation.SetupForwardAuth(ctx, config.TrustedProxies); err != nil {
		return err
	}
	if err := app.backups.CleanSpools(ctx); err != nil {
		return err
	}
	if err := definitions.EnsureDefaultFeeds(ctx, app.store.Catalog); err != nil {
		return err
	}
	if err := mappings.EnsureDefaults(ctx, app.store.Catalog); err != nil {
		return err
	}
	if err := app.managed.ImportIRCBaseline(ctx); err != nil {
		return err
	}
	app.downloadJobs = app.newDownloadWorkers()
	app.setupNotifications(config)
	if app.plugins, err = pluginservice.New(app.store, app.stateDir, config.PluginsAllow, config.PluginMaxMemoryMiB, app.pluginOutbound, app.pluginParseRelease); err != nil {
		return err
	}
	tasks := housekeeping.NewRegistry()
	app.housekeeping = housekeeping.NewService(app.store, tasks)
	cluster := metrics.NewCluster(app.store, []string{river.QueueDefault, workflow.TVQueue, workflow.IOQueue}, app.managed.IndexerBudgets)
	reg, err := registry.Collect(app.modules(config, cluster)...)
	if err != nil {
		return err
	}
	app.registrar = reg
	if err := app.setupHealth(config, reg, cluster); err != nil {
		return err
	}
	if err := reg.BindHousekeepers(tasks); err != nil {
		return err
	}
	processGatherer, err := reg.Gatherer(registry.ProcessMetrics)
	if err != nil {
		return err
	}
	clusterGatherer, err := reg.Gatherer(registry.ClusterMetrics)
	if err != nil {
		return err
	}
	metrics.Default.SetGatherer(processGatherer)
	cluster.SetGatherer(clusterGatherer)
	app.setupScans(config.NodeID)
	app.managed.ConfigureIRC(config.NodeID, app.nodeID)
	workers, err := reg.Workers()
	if err != nil {
		return err
	}
	nodeService, nodeQueues, err := node.NewService(ctx, app.store.State.DB, app.nodeID, BuildVersion, config.Roles, config.Tools)
	if err != nil {
		return err
	}
	app.node = nodeService
	app.scheduler = schedule.New(app.store, app.nodeID, node.NodeQueue)
	if err := reg.BindScheduler(app.scheduler); err != nil {
		return err
	}
	if err := app.store.ConfigureQueue(workers, append(reg.Queues(), nodeQueues...)...); err != nil {
		return err
	}
	// Keep routing and the River insert inside the publisher's transaction.
	naming := app.namingService()
	app.store.OnPublish = func(ctx context.Context, tx *store.Tx, row *ent.Event) error {
		if err := app.profiles.OnPublish(ctx, tx, row); err != nil {
			return err
		}
		if err := app.wakeIdentityWork(ctx, tx, row); err != nil {
			return err
		}
		if err := naming.OnPublish(ctx, tx, row); err != nil {
			return err
		}
		if _, ok := reg.LookupEvent(row.Type); !ok {
			return nil
		}
		return app.notifications.OnPublish(ctx, tx, row)
	}
	app.store.NodeID = config.NodeID
	app.store.Audience = func(_ string, kind string, payload json.RawMessage) *store.Audience {
		return httpapi.ChangeAudience(isScanEvent, kind, payload)
	}
	app.tailer = store.NewChangeTailer(app.store, metrics.ObserveEventLogLag, app.plugins.OnChanges)
	app.events = httpapi.NewStoreEventLog(app.store, app.tailer.Changed)
	return app.setupSchedules(ctx)
}

func (app *App) Start(ctx context.Context) error {
	if app.registrar != nil {
		if err := app.registrar.Ready(); err != nil {
			return err
		}
	}
	defer app.started.Store(true)
	if err := app.integrity.MarkRunning(app.stateDir); err != nil {
		return fmt.Errorf("write unclean-shutdown marker: %w", err)
	}
	app.node.Start(ctx)
	// An api-only node does not claim jobs or hold leases (ARC-029).
	if app.isWorker() {
		if err := importing.RecoverFileDeletions(ctx, app.store, app.SuppressWatch); err != nil {
			slog.WarnContext(ctx, "Could not recover all file deletions", "error", err)
		}
		if err := app.namingService().RecoverRenames(ctx); err != nil {
			return err
		}
		if err := app.store.Queue.Start(ctx); err != nil {
			return err
		}
	}
	app.tailer.Start(ctx)
	if app.observability != nil {
		app.observability.health.Start(ctx)
	}
	app.plugins.Start(ctx)
	if app.isWorker() {
		app.startScans(ctx)
		app.managed.StartIRC(ctx)
		app.scheduler.Start(ctx)
	}
	return app.startSetupURL(ctx)
}

func (app *App) Stop(ctx context.Context) error {
	app.stopSetupURL()
	if app.observability != nil {
		app.observability.health.Stop()
	}
	app.tailer.Stop()
	app.stopScans()
	app.managed.StopIRC()
	app.scheduler.Stop(ctx, true)
	app.plugins.Stop()
	var queueErr error
	if app.isWorker() {
		queueErr = app.store.Queue.StopAndCancel(ctx)
	}
	if err := errors.Join(queueErr, app.node.StopContext(ctx)); err != nil {
		return err
	}
	if err := app.store.CheckpointShutdown(ctx); err != nil {
		return err
	}
	app.integrity.MarkStopped()
	return nil
}

func (app *App) Close() error {
	app.stopSetupURL()
	app.stopScans()
	app.managed.StopIRC()
	app.scheduler.Stop(context.Background(), false)
	app.plugins.Close()
	app.tailer.Stop()
	app.node.Stop()
	app.closeOutboundHTTP()
	app.closeTorrentClient()
	if app.notifications != nil {
		app.notifications.Close()
	}
	var err error
	if app.files != nil {
		err = app.files.Close()
	}
	return errors.Join(err, app.store.Close())
}

// Ready reports whether this node can serve (ARC-031, PLT-095): the
// database answers, the node is not draining and, on PostgreSQL, the LISTEN
// session is subscribed once the node has started. Domain health never
// affects it.
func (app *App) Ready(ctx context.Context) error {
	if app.draining.Load() {
		return errDraining
	}
	if err := app.store.State.DB.PingContext(ctx); err != nil {
		return err
	}
	if app.store.IsPostgres() && app.started.Load() && !app.store.ListenerSubscribed() {
		return errListenerDown
	}
	return nil
}

var (
	errDraining     = errors.New("node is draining")
	errListenerDown = errors.New("PostgreSQL LISTEN session is not subscribed")
)

// Drain makes Ready fail so load balancers stop routing to this node before
// it stops (PLT-026 step 1).
func (app *App) Drain() { app.draining.Store(true) }

func (app *App) Backup(ctx context.Context, path string) error {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	if err := app.rootMu.Adoption().CheckWrite(ctx, path); err != nil {
		return err
	}
	return app.store.State.Backup(ctx, path)
}

func problem(status int, code, detail string) error {
	return &httpapi.Problem{Status: status, Code: code, Detail: detail}
}

func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 20*time.Second)
}

// isWorker reports whether this node claims jobs and holds leases.
func (app *App) isWorker() bool { return app.node.IsWorker() }

// pcdRepository also supports fixtures that construct an App around a store.
// Such apps did not install a materialisation parser hook.
func (app *App) pcdRepository() *pcdstore.Repository {
	if app.pcdRepo != nil {
		return app.pcdRepo
	}
	return pcdstore.New(app.store, nil)
}
