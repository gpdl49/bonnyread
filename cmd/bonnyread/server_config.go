package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/node"
)

func serverConfig(cfg bootstrapConfig, adoptionRoots []string) (app.Config, error) {
	database, err := parseDatabase(cfg["BONNYREAD_DB_DSN"])
	if err != nil {
		return app.Config{}, err
	}
	database, err = configureDatabase(database, cfg)
	if err != nil {
		return app.Config{}, err
	}
	// River and the doorbell each hold a connection in the shared pool.
	if database.IsPostgres() && cfg.value("BONNYREAD_DB_LISTEN_DSN") == "" && cfg.integer("BONNYREAD_DB_MAX_CONNS") < 4 {
		return app.Config{}, errors.New("BONNYREAD_DB_MAX_CONNS must be at least 4 without BONNYREAD_DB_LISTEN_DSN")
	}
	publicOrigin, base, err := splitBaseURL(cfg.value("BONNYREAD_BASE_URL"))
	if err != nil {
		return app.Config{}, err
	}
	blackholeOwner, err := blackholeOwnerConfig(cfg)
	if err != nil {
		return app.Config{}, err
	}
	radarr, err := readSettingsPreviewSource(cfg, "RADARR")
	if err != nil {
		return app.Config{}, err
	}
	sonarr, err := readSettingsPreviewSource(cfg, "SONARR")
	if err != nil {
		return app.Config{}, err
	}
	config := app.Config{
		Database: database, StateDir: cfg.stateDir(), AdoptionRoots: adoptionRoots,
		RadarrPreview: radarr, SonarrPreview: sonarr,
		LocalPairing: cfg.value("BONNYREAD_LOCAL_ENDPOINT") != "",
		DownloadDir:  cfg.value("BONNYREAD_DOWNLOAD_DIR"), LibraryDir: cfg.value("BONNYREAD_LIBRARY_DIR"),
		TVLibraryDir:  cfg.value("BONNYREAD_TV_LIBRARY_DIR"),
		IndexerOrigin: cfg.value("BONNYREAD_INDEXER_URL"), IndexerKey: cfg.value("BONNYREAD_INDEXER_KEY"),
		NZBFastOrigin: cfg.value("BONNYREAD_NZBFAST_URL"), NZBFastKey: cfg.value("BONNYREAD_NZBFAST_KEY"),
		OwnerName:               cfg.value("BONNYREAD_BOOTSTRAP_OWNER_USERNAME"),
		OwnerPasswordFile:       cfg["BONNYREAD_BOOTSTRAP_OWNER_PASSWORD"].file,
		BootstrapOwnerOIDCGroup: cfg.value("BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP"),
		BlackholeOwner:          blackholeOwner,
		NodeID:                  cfg.value("BONNYREAD_NODE_ID"), BackupDir: cfg.value("BONNYREAD_BACKUP_DIR"),
		BackupPassphrase: cfg.value("BONNYREAD_BACKUP_PASSPHRASE"),
		BackupMaxAge:     cfg.duration("BONNYREAD_BACKUP_MAX_AGE"), BackupInterval: cfg.duration("BONNYREAD_BACKUP_INTERVAL"),
		BackupUploadMaxBytes: cfg.integer("BONNYREAD_BACKUP_IMPORT_MAX_BYTES"),
		ListenAddress:        cfg.value("BONNYREAD_HTTP_ADDR"), PublicOrigin: publicOrigin, MountPath: base,
		TVDBOrigin: cfg.value("BONNYREAD_TVDB_ORIGIN"), TMDbOrigin: cfg.value("BONNYREAD_TMDB_ORIGIN"),
		SetupURLLog:             cfg.enabled("BONNYREAD_SETUP_URL_LOG"),
		NZBFastKeepCompleted:    !cfg.enabled("BONNYREAD_NZBFAST_REMOVE_COMPLETED"),
		NZBFastKeepFailed:       !cfg.enabled("BONNYREAD_NZBFAST_REMOVE_FAILED"),
		ProfileDatabaseDefaults: cfg.enabled("BONNYREAD_PROFILE_DEFAULTS"),
		DisableScripts:          !cfg.enabled("BONNYREAD_ALLOW_SCRIPTS"),
		PluginsAllow:            cfg.value("BONNYREAD_PLUGINS_ALLOW"),
		PluginMaxMemoryMiB:      uint32(cfg.integer("BONNYREAD_PLUGINS_MAX_MEMORY_MIB")),
		AuditRetentionDays:      int(cfg.integer("BONNYREAD_AUDIT_RETENTION_DAYS")),
		PasswordHash:            passwordHashConfig(cfg),
	}
	config.DownloadUnresolvedAfter = cfg.duration("BONNYREAD_DOWNLOAD_UNRESOLVED_AFTER")
	if !database.IsPostgres() {
		config.NodeID = resolveNodeID(config.NodeID)
	}
	if config.Roles, err = node.ParseRoles(cfg.value("BONNYREAD_ROLES")); err != nil {
		return app.Config{}, fmt.Errorf("BONNYREAD_ROLES: %w", err)
	}
	if config.TrustedProxies, err = identity.ParseTrustedProxies(cfg.value("BONNYREAD_TRUSTED_PROXIES")); err != nil {
		return app.Config{}, err
	}
	if value := cfg.value("BONNYREAD_OIDC_SEED"); value != "" {
		if config.OIDCSeed, err = httpapi.ParseOIDCSeed(value, os.ReadFile); err != nil {
			return app.Config{}, err
		}
	}
	if cfg.value("BONNYREAD_TLS_MODE") == "files" && (cfg.value("BONNYREAD_TLS_CERT_FILE") == "" || cfg.value("BONNYREAD_TLS_KEY_FILE") == "") {
		return app.Config{}, errors.New("BONNYREAD_TLS_MODE=files requires BONNYREAD_TLS_CERT_FILE and BONNYREAD_TLS_KEY_FILE")
	}
	return config, nil
}

func passwordHashConfig(cfg bootstrapConfig) identity.PasswordHashConfig {
	return identity.PasswordHashConfig{
		MemoryKiB:   uint32(cfg.integer("BONNYREAD_ARGON2_MEMORY_KIB")),
		Iterations:  uint32(cfg.integer("BONNYREAD_ARGON2_TIME")),
		Parallelism: uint8(cfg.integer("BONNYREAD_ARGON2_PARALLELISM")),
	}
}

func validateBaseURL(raw string) error {
	_, _, err := splitBaseURL(raw)
	return err
}

func splitBaseURL(raw string) (string, string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return "", "", errors.New("must be an absolute HTTP or HTTPS URL without credentials, query or fragment")
	}
	base, err := basePath(u.EscapedPath())
	if err != nil {
		return "", "", err
	}
	return u.Scheme + "://" + u.Host, base, nil
}

// blackholeOwnerConfig reads this node's torrent blackhole identity. Both
// variables are UUIDs provisioned for this node and its local filesystem;
// neither may be copied to another node.
func blackholeOwnerConfig(cfg bootstrapConfig) (model.BlackholeOwner, error) {
	node, namespace := cfg.value("BONNYREAD_BLACKHOLE_NODE_ID"), cfg.value("BONNYREAD_BLACKHOLE_NAMESPACE_ID")
	if node == "" && namespace == "" {
		return model.BlackholeOwner{}, nil
	}
	nodeID, err := uuid.Parse(node)
	if err != nil || nodeID == uuid.Nil {
		return model.BlackholeOwner{}, errors.New("BONNYREAD_BLACKHOLE_NODE_ID must be a UUID")
	}
	namespaceID, err := uuid.Parse(namespace)
	if err != nil || namespaceID == uuid.Nil || namespaceID == nodeID {
		return model.BlackholeOwner{}, errors.New("BONNYREAD_BLACKHOLE_NAMESPACE_ID must be a different UUID")
	}
	return model.BlackholeOwner{Node: nodeID, Namespace: namespaceID}, nil
}
