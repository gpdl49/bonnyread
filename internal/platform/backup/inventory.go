package backup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	ScheduledRetention         = 7
	PreMigrationRetention      = 3
	DefaultInterval            = 7 * 24 * time.Hour
	KindExport            Kind = "export"
)

const sanitisedLabel = "sanitised-reenter-secrets"

const (
	archiveStamp    = `-[0-9]{8}T[0-9]{6}Z`
	migrationPrefix = `pre-(?:[0-9]{14}|river-[0-9]{5,})`
)

var archiveName = regexp.MustCompile(`^(?:(?:bonnyread-[A-Za-z0-9._+-]+|scheduled|export|export-sanitised-reenter-secrets|` +
	migrationPrefix + `)` + archiveStamp + `(?:-[a-f0-9]{16})?\.tar\.zst(?:\.age)?|` + migrationPrefix + archiveStamp + `\.db)$`)
var timestampInName = regexp.MustCompile(`[0-9]{8}T[0-9]{6}Z`)

type Entry struct {
	Name       string
	Kind       Kind
	Size       int64
	CreatedAt  time.Time
	ModifiedAt time.Time
	Encrypted  bool
	Sanitised  bool
	LegacyRaw  bool
}

// ManagedName identifies files the backup service is allowed to operate on.
func ManagedName(name string) bool {
	return filepath.Base(name) == name && archiveName.MatchString(name)
}

func LogicalFilename(at time.Time, sanitised, encrypted bool) string {
	prefix := "export"
	if sanitised {
		prefix += "-" + sanitisedLabel
	}
	return ManagedFilename(prefix, at, "", encrypted)
}

func ManagedFilename(prefix string, at time.Time, nonce string, encrypted bool) string {
	name := prefix + "-" + at.UTC().Format("20060102T150405Z")
	if nonce != "" {
		name += "-" + nonce
	}
	name += ".tar.zst"
	if encrypted {
		name += ".age"
	}
	return name
}

func List(directory string) ([]Entry, error) {
	files, err := os.ReadDir(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return []Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(files))
	for _, file := range files {
		name := file.Name()
		if !ManagedName(name) || !file.Type().IsRegular() {
			continue
		}
		info, err := file.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		timestamps := timestampInName.FindAllString(name, -1)
		at, err := time.Parse("20060102T150405Z", timestamps[len(timestamps)-1])
		if err != nil {
			continue
		}
		entry := Entry{
			Name: name, Kind: KindManual, Size: info.Size(), CreatedAt: at, ModifiedAt: info.ModTime(),
			Encrypted: strings.HasSuffix(name, ".age"), Sanitised: strings.HasPrefix(name, "export-"+sanitisedLabel+"-"),
			LegacyRaw: strings.HasSuffix(name, ".db"),
		}
		switch {
		case strings.HasPrefix(name, "scheduled-"):
			entry.Kind = KindScheduled
		case strings.HasPrefix(name, "pre-"):
			entry.Kind = KindPreMigration
		case strings.HasPrefix(name, "export-"):
			entry.Kind = KindExport
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		if comparison := b.CreatedAt.Compare(a.CreatedAt); comparison != 0 {
			return comparison
		}
		return strings.Compare(b.Name, a.Name)
	})
	return entries, nil
}

// NewestPhysical returns the last completed physical archive write. Legacy
// pre-migration database files and logical exports do not satisfy backup age.
func NewestPhysical(directory string) (time.Time, error) {
	entries, err := List(directory)
	if err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	for _, entry := range entries {
		if entry.Kind != KindExport && !entry.LegacyRaw && entry.ModifiedAt.After(latest) {
			latest = entry.ModifiedAt
		}
	}
	return latest, nil
}

func Prune(directory string, kind Kind, keep int) error {
	entries, err := List(directory)
	if err != nil {
		return err
	}
	var count int
	for _, entry := range entries {
		if entry.Kind != kind {
			continue
		}
		if count >= keep {
			if err := os.Remove(filepath.Join(directory, entry.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		count++
	}
	return nil
}

// BackupSlot returns the UTC cadence boundary for a scheduled backup. A
// restart in the same slot reuses the previously published archive.
func BackupSlot(at time.Time, interval time.Duration) time.Time {
	monday := time.Date(1970, 1, 5, 0, 0, 0, 0, time.UTC)
	elapsed := at.Sub(monday)
	return at.UTC().Add(-elapsed % interval).Truncate(time.Second)
}
