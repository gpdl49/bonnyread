package scanning

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/riverqueue/river/rivertype"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/unmappedfile"
)

type RootVisibility func(context.Context, *ent.RootFolder) (bool, error)

var ErrRootNotFound = errors.New("Movie or TV root folder not found.")

type ScanAccepted struct {
	JobId   string
	RootId  string
	Mode    string
	Running bool
}

type ScanResource struct {
	Counts          *eventCounts
	Error           *string
	FinishedAt      *time.Time
	IntervalSeconds int
	LastFullScanAt  *time.Time

	MediaKind    *string
	MissingFiles int
	Mode         *string
	Path         string
	QueuedAt     *time.Time
	ReadOnly     bool
	RootId       string
	StartedAt    *time.Time

	Status string

	Trigger       *string
	UnmappedFiles int

	Watch bool

	WatcherNode *string
}

type MissingFile struct {
	DeleteAfter time.Time

	Episodes *string
	Id       string

	ItemId string

	MediaKind    *string
	MissingSince time.Time
	Path         string
	RootId       string
	SizeBytes    int64

	Title string

	Year int
}

type UnmappedFile struct {
	FirstSeen time.Time
	Folder    string
	ItemId    *string
	Path      string

	Reason    string
	RootId    string
	SizeBytes int64
}

// ScanRootFolder queues a rescan of a movie or TV root (06-import.md §18).
// The caller needs library:execute:import on the root's library groups.
func (service *Service) ScanRootFolder(ctx context.Context, rootID string, mode string, authorize func(context.Context, *ent.RootFolder) error) (ScanAccepted, error) {
	service.rootLock.Lock()
	defer service.rootLock.Unlock()
	root, err := ScanRoots(service.store.Catalog).Where(rootfolder.IDEQ(rootID)).Only(ctx)
	if ent.IsNotFound(err) {
		return ScanAccepted{}, ErrRootNotFound
	}
	if err != nil {
		return ScanAccepted{}, err
	}
	if err := authorize(ctx, root); err != nil {
		return ScanAccepted{}, err
	}
	if mode != string(libraryscan.ModeLight) {
		mode = string(libraryscan.ModeFull)
	}
	var job *rivertype.JobRow
	err = service.store.Transact(ctx, func(tx *store.Tx) error {
		job, err = service.Enqueue(ctx, tx, Args{RootID: root.ID, Mode: string(mode), Trigger: TriggerManual})
		return err
	})
	if err != nil {
		return ScanAccepted{}, err
	}
	return ScanAccepted{JobId: strconv.FormatInt(job.ID, 10), RootId: root.ID,
		Mode: mode, Running: job.State == rivertype.JobStateRunning}, nil
}

// visibleRoots returns the movie and TV roots whose rows are in the
// caller's library:read scope for their kind (IAM-064), ordered by path.
func (service *Service) visibleRoots(ctx context.Context, visible RootVisibility) ([]*ent.RootFolder, error) {
	roots, err := ScanRoots(service.store.Catalog).Order(ent.Asc(rootfolder.FieldPath), ent.Asc(rootfolder.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]*ent.RootFolder, 0, len(roots))
	for _, root := range roots {
		allowed, err := visible(ctx, root)
		if err != nil {
			return nil, err
		}
		if allowed {
			result = append(result, root)
		}
	}
	return result, nil
}

func scanTime(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := time.UnixMilli(*ms).UTC()
	return &t
}

// ListLibraryScans reports the scan status of each visible movie root.
func (service *Service) ListLibraryScans(ctx context.Context, visible RootVisibility) ([]ScanResource, error) {
	service.rootLock.Lock()
	defer service.rootLock.Unlock()
	result := []ScanResource{}
	roots, err := service.visibleRoots(ctx, visible)
	if err != nil {
		return result, err
	}
	for _, root := range roots {
		kind := string(root.MediaKind)
		body := ScanResource{RootId: root.ID, Path: root.Path, MediaKind: &kind, ReadOnly: root.ReadOnly, Status: "idle",
			Watch: true, IntervalSeconds: 12 * 60 * 60}
		row, err := service.store.Catalog.LibraryScan.Get(ctx, root.ID)
		switch {
		case ent.IsNotFound(err):
		case err != nil:
			return result, err
		default:
			mode := string(row.Mode)
			body.Status, body.Mode, body.Watch, body.IntervalSeconds = string(row.Status), &mode, row.Watch, int(row.IntervalS)
			body.QueuedAt, body.StartedAt = scanTime(row.QueuedAtMs), scanTime(row.StartedAtMs)
			body.FinishedAt, body.LastFullScanAt = scanTime(row.FinishedAtMs), scanTime(row.LastFullAtMs)
			if row.Trigger != "" {
				body.Trigger = &row.Trigger
			}
			if row.Error != "" {
				body.Error = &row.Error
			}
			if len(row.Counts) != 0 {
				var counts eventCounts
				if err := json.Unmarshal(row.Counts, &counts); err == nil {
					body.Counts = &counts
				}
			}
		}
		if body.MissingFiles, err = service.store.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID),
			catalogfile.StateEQ(catalogfile.StateMissing), catalogfile.HasLinks()).Count(ctx); err != nil {
			return result, err
		}
		if body.UnmappedFiles, err = service.store.Catalog.UnmappedFile.Query().Where(unmappedfile.RootIDEQ(root.ID)).Count(ctx); err != nil {
			return result, err
		}
		if service.leases != nil {
			if node, live, err := service.LeaseHolder(ctx, libraryscan.LeaseName(root.ID)); err == nil && live {
				body.WatcherNode = &node
			}
		}
		result = append(result, body)
	}
	return result, nil
}

// rootFilter narrows the visible roots to one requested root. An unknown or
// invisible root yields no rows rather than an error.
func (service *Service) rootFilter(ctx context.Context, rootID string, visible RootVisibility) ([]string, error) {
	roots, err := service.visibleRoots(ctx, visible)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(roots))
	for _, root := range roots {
		if rootID == "" || root.ID == rootID {
			ids = append(ids, root.ID)
		}
	}
	return ids, nil
}

// ListMissingFiles lists catalogued files a scan no longer finds (DOM-064).
func (service *Service) ListMissingFiles(ctx context.Context, rootID string, visible RootVisibility, movie, tv func(context.Context, []string) ([]MissingFile, error)) ([]MissingFile, error) {
	service.rootLock.Lock()
	defer service.rootLock.Unlock()
	result := []MissingFile{}
	roots, err := service.rootFilter(ctx, rootID, visible)
	if err != nil || len(roots) == 0 {
		return result, err
	}
	files, err := movie(ctx, roots)
	if err != nil {
		return result, err
	}
	result = append(result, files...)
	tvFiles, err := tv(ctx, roots)
	if err != nil {
		return result, err
	}
	result = append(result, tvFiles...)
	slices.SortStableFunc(result, func(a, b MissingFile) int { return a.MissingSince.Compare(b.MissingSince) })
	return result, nil
}

// ListUnmappedFiles lists video files no movie owns. Paths catalogued since
// the last scan are left out.
func (service *Service) ListUnmappedFiles(ctx context.Context, rootID string, visible RootVisibility) ([]UnmappedFile, error) {
	service.rootLock.Lock()
	defer service.rootLock.Unlock()
	result := []UnmappedFile{}
	roots, err := service.rootFilter(ctx, rootID, visible)
	if err != nil || len(roots) == 0 {
		return result, err
	}
	rows, err := service.store.Catalog.UnmappedFile.Query().Where(unmappedfile.RootIDIn(roots...)).
		Order(ent.Asc(unmappedfile.FieldRootID), ent.Asc(unmappedfile.FieldPath)).All(ctx)
	if err != nil {
		return result, err
	}
	for _, row := range rows {
		known, err := service.store.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(row.RootID), catalogfile.PathEQ(row.Path)).Exist(ctx)
		if err != nil {
			return result, err
		}
		if known {
			continue
		}
		item := UnmappedFile{RootId: row.RootID, Path: row.Path, Folder: row.Folder, Reason: string(row.Reason),
			SizeBytes: row.SizeBytes, FirstSeen: time.UnixMilli(row.FirstSeenMs).UTC()}
		if row.ItemID != nil {
			id := strconv.FormatInt(*row.ItemID, 10)
			if id != "" {
				item.ItemId = &id
			}
		}
		result = append(result, item)
	}
	return result, nil
}
