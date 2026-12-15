package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	FormatVersion       = 1
	ManifestName        = "manifest.json"
	ArchiveDatabaseName = "bonnyread.db"
	ContentPhysical     = "physical_database"
	DialectSQLite       = "sqlite"
	DialectPostgres     = "postgres"
	ContentLogical      = "logical_export"
	LogicalMemberName   = "entities.ndjson"
)

// Kind labels how a backup was requested. Scheduling and persistence are wired elsewhere.
type Kind string

const (
	KindManual       Kind = "manual"
	KindScheduled    Kind = "scheduled"
	KindPreMigration Kind = "pre_migration"
)

// Manifest is the versioned JSON metadata stored inside every physical SQLite archive.
type Manifest struct {
	FormatVersion  int       `json:"format_version"`
	AppVersion     string    `json:"app_version"`
	SchemaVersion  string    `json:"schema_version"`
	Dialect        string    `json:"dialect"`
	CreatedAt      time.Time `json:"created_at"`
	Node           string    `json:"node"`
	Encrypted      bool      `json:"encrypted"`
	Content        string    `json:"content"`
	Kind           Kind      `json:"kind,omitempty"`
	Sanitised      bool      `json:"sanitised,omitempty"`
	DatabaseMember string    `json:"database_member"`
}

// Meta is caller-supplied metadata for a new physical archive.
type Meta struct {
	AppVersion    string
	SchemaVersion string
	Node          string
	Kind          Kind
	Passphrase    string
	CreatedAt     time.Time
}

func (m Meta) manifest() Manifest {
	created := m.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	return Manifest{
		FormatVersion:  FormatVersion,
		AppVersion:     m.AppVersion,
		SchemaVersion:  m.SchemaVersion,
		Dialect:        DialectSQLite,
		CreatedAt:      created.UTC(),
		Node:           m.Node,
		Encrypted:      m.Passphrase != "",
		Content:        ContentPhysical,
		Kind:           m.Kind,
		DatabaseMember: ArchiveDatabaseName,
	}
}

func (m Manifest) validate(binarySchemaVersion, wantDialect string) error {
	if m.FormatVersion != FormatVersion {
		return fmt.Errorf("%w: manifest format %d", ErrUnsupportedManifest, m.FormatVersion)
	}
	if wantDialect != "" && m.Dialect != wantDialect {
		return fmt.Errorf("%w: archive %q", ErrDialectMismatch, m.Dialect)
	}
	if (m.Content != "" && m.Content != ContentPhysical) || m.Sanitised {
		return fmt.Errorf("%w: content %q", ErrUnsupportedManifest, m.Content)
	}
	if binarySchemaVersion != "" && schemaNewer(m.SchemaVersion, binarySchemaVersion) {
		return fmt.Errorf("%w: archive schema %q > binary %q", ErrSchemaTooNew, m.SchemaVersion, binarySchemaVersion)
	}
	if m.DatabaseMember != "" && m.DatabaseMember != ArchiveDatabaseName {
		return fmt.Errorf("%w: database member %q", ErrUnsupportedManifest, m.DatabaseMember)
	}
	return nil
}

func schemaNewer(archive, binary string) bool {
	return strings.Compare(archive, binary) > 0
}

func decodeManifest(raw []byte) (Manifest, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var manifest Manifest
	if err := dec.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	if manifest.DatabaseMember == "" {
		manifest.DatabaseMember = ArchiveDatabaseName
	}
	if manifest.Content == "" {
		manifest.Content = ContentPhysical
	}
	if manifest.Dialect == "" {
		return Manifest{}, fmt.Errorf("%w: missing dialect", ErrCorruptArchive)
	}
	if manifest.AppVersion == "" || manifest.SchemaVersion == "" || manifest.Node == "" {
		return Manifest{}, fmt.Errorf("%w: incomplete manifest", ErrCorruptArchive)
	}
	if manifest.CreatedAt.IsZero() {
		return Manifest{}, fmt.Errorf("%w: missing created_at", ErrCorruptArchive)
	}
	return manifest, nil
}

func encodeManifest(m Manifest) ([]byte, error) {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// ArchiveFilename returns the outer archive name from PLT-109 / DEP-080.
func ArchiveFilename(appVersion string, at time.Time) string {
	safe := strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(appVersion)
	if safe == "" {
		safe = "unknown"
	}
	return fmt.Sprintf("bonnyread-%s-%s.tar.zst", safe, at.UTC().Format("20060102T150405Z"))
}

// ErrUnsupportedManifest means the manifest version or fields are not handled.
var ErrUnsupportedManifest = errors.New("unsupported backup manifest")
