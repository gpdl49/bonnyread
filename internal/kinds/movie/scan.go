package movie

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type Scanner struct{}

// ScanCatalog loads a movie root's catalogued files and their movies.
func (Scanner) ScanCatalog(ctx context.Context, catalog *ent.Client, root *ent.RootFolder, input *libraryscan.Input) error {
	files, err := catalogrow.MovieFiles(ctx, catalog, catalogfile.RootFolderIDEQ(root.ID))
	if err != nil {
		return err
	}
	movieIDs := make([]int64, 0, len(files))
	for _, file := range files {
		input.Known = append(input.Known, scanning.KnownFile(file.CatalogFile, file.ItemID))
		movieIDs = append(movieIDs, file.ItemID)
	}
	movies, err := catalogrow.Movies(ctx, catalog, item.IDIn(movieIDs...))
	if err != nil {
		return err
	}
	for _, m := range movies {
		input.Movies = append(input.Movies, libraryscan.Movie{ID: m.ID, Title: m.Title, Year: m.Year})
	}
	return nil
}

// FollowSlotPath moves an adopted movie's slot path to the folder its file
// was moved to (IMP-079), so the item keeps pointing at its folder. The
// update is fenced on the slot path the scan saw: a concurrent change wins
// and this one is skipped. The change is audited and published as
// slot.moved. A slot whose old folder still holds another file of the
// movie, or whose new folder is another movie's slot, is left alone.
func (Scanner) FollowSlotPath(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, root *ent.RootFolder, move libraryscan.Move) error {
	fromFolder, toFolder := path.Dir(move.From), path.Dir(move.To)
	if fromFolder == toFolder {
		return nil
	}
	from := filepath.Join(root.Path, filepath.FromSlash(fromFolder))
	to := filepath.Join(root.Path, filepath.FromSlash(toFolder))
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, move.ItemID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || item.SlotPath != from {
		return err // first-live movies have no slot path; others moved already
	}
	others, err := catalogrow.MovieFilesOf(ctx, tx.Catalog, item.ID, catalogfile.RootFolderIDEQ(root.ID), catalogfile.IDNEQ(int64(move.ID)))
	if err != nil {
		return err
	}
	if slices.ContainsFunc(others, func(f catalogrow.MovieFile) bool { return path.Dir(f.Path) == fromFolder }) {
		return nil
	}
	// The TitleSlot is the placement of record (DOM-043).
	taken, err := tx.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(root.ID), titleslot.PathEQ(toFolder),
		titleslot.IDNEQ(item.TitleSlotID)).Exist(ctx)
	if err != nil || taken {
		return err
	}
	n, err := tx.Catalog.TitleSlot.Update().Where(titleslot.IDEQ(item.TitleSlotID), titleslot.RootFolderIDEQ(root.ID),
		titleslot.PathEQ(fromFolder)).SetPath(toFolder).Save(ctx)
	if err != nil || n == 0 {
		return err
	}
	id, fileID := item.APIID(), strconv.Itoa(move.ID)
	if err := audit.Record(identity.AuditRecord{
		Action: "movie.slot_path_moved", System: "job:library_scan", Outcome: auditevent.OutcomeOk,
		TargetType: "movie", TargetID: id, TargetName: item.Title,
		Diff: map[string]any{"slotPath": map[string]any{"from": from, "to": to}, "rootId": root.ID, "mediaFileId": fileID},
	}); err != nil {
		return err
	}
	return tx.Publish(ctx, "library", slotMoved, struct {
		From        string `json:"from"`
		ItemID      string `json:"itemId"`
		MediaFileID string `json:"mediaFileId"`
		RootID      string `json:"rootId"`
		To          string `json:"to"`
		Type        string `json:"type"`
	}{From: from, ItemID: id, MediaFileID: fileID, RootID: root.ID, To: to, Type: slotMoved})
}

const slotMoved = "slot.moved"

// MovieDeletedNotice returns a function that sends file.deleted (IMP-095)
// for a file about to be removed from the library. Call it after the delete,
// in the same transaction.
func MovieDeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, owner int64, reason string) (func() error, error) {
	data := map[string]any{
		"file":   map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes},
		"reason": reason,
	}
	subject := contract.Subject{Kind: "media_file", ID: strconv.FormatInt(file.ID, 10)}
	if owner != 0 {
		item, err := catalogrow.MovieByID(ctx, tx.Catalog, owner)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		if item != nil {
			data["itemId"], data["slot"] = item.APIID(), item.Slot
			subject = contract.Subject{Kind: "movie", ID: item.APIID(), Slot: item.Slot}
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return func() error {
		return tx.Publish(ctx, "notifications", contract.FileDeleted, contract.Source{
			Actor: contract.Actor{Type: "system", ID: "library_scan"}, Subject: subject, Data: payload,
		})
	}, nil
}

// notifyScanImport sends file.imported for a file a scan linked in place
// (IMP-079 item 3, IMP-095). It carries no download; fromScan marks it.
func notifyScanImport(ctx context.Context, tx *store.Tx, movieID int64, file *ent.CatalogFile) error {
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, movieID)
	if err != nil {
		return err
	}
	id := item.APIID()
	rel := filepath.ToSlash(file.Path)
	data := map[string]any{
		"targets": []map[string]string{{"itemId": id, "slot": item.Slot}},
		"file":    map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": rel, "sizeBytes": file.SizeBytes},
		"source":  string(catalogfile.SourceRescan), "sourcePath": rel, "transferMethod": string(catalogfile.TransferInPlace),
		"fromScan": true,
	}
	if file.FileKey != nil {
		data["inode"] = *file.FileKey
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", contract.FileImported, contract.Source{
		Actor: contract.Actor{Type: "system", ID: "library_scan"}, Subject: contract.Subject{Kind: "movie", ID: id, Slot: item.Slot},
		Data: payload,
	})
}

func (Scanner) ScanEvidenceName(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile, rel string) (string, error) {
	name := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	// The release a download imported into this file names it.
	imported, err := catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported),
		download.HasTargetsWith(downloadtarget.MediaFileIDEQ(file.ID))).Order(ent.Desc(download.FieldID)).First(ctx)
	if err == nil {
		name = imported.ReleaseTitle
	}
	return name, nil
}

func (Scanner) FileQuality(engine releaseparser.Engine, name, _ string, info *libraryscan.MediaInfo) string {
	parsed, err := engine.ParseMovie(name)
	attrs := parsed.Attributes
	resolution := attrs.Resolution
	if info != nil {
		if probed := info.Resolution(); probed > 0 {
			resolution = probed
		}
	}
	if err != nil && resolution == 0 {
		return ""
	}
	derived := quality.Derive(attrs.Source, resolution, attrs.Modifier)
	if derived == quality.Unknown {
		return ""
	}
	return derived
}

// LinkScannedFile records a movie link and notice in the scan transaction.
func (Scanner) LinkScannedFile(ctx context.Context, tx *store.Tx, rootID string, link libraryscan.Link, key string) (bool, error) {
	file, err := moviecatalog.AddMovieFile(ctx, tx, link.ItemID, moviecatalog.MovieFileInput{RootID: rootID, Path: link.Path,
		SizeBytes: link.Size, MtimeNs: link.MtimeNs, FileKey: key, Source: catalogfile.SourceRescan, Transfer: catalogfile.TransferInPlace})
	if errors.Is(err, moviecatalog.ErrMovieHasNoSlot) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := notifyScanImport(ctx, tx, link.ItemID, file); err != nil {
		return false, err
	}
	return true, nil
}
func MissingFiles(ctx context.Context, catalog *ent.Client, roots []string, grace time.Duration) ([]scanning.MissingFile, error) {
	files, err := catalogrow.MovieFiles(ctx, catalog, catalogfile.RootFolderIDIn(roots...), catalogfile.StateEQ(catalogfile.StateMissing))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b catalogrow.MovieFile) int {
		if c := a.MissingSince.Compare(*b.MissingSince); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	ids := make([]int64, 0, len(files))
	for _, file := range files {
		ids = append(ids, file.ItemID)
	}
	movies, err := catalogrow.Movies(ctx, catalog, item.IDIn(ids...))
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*catalogrow.Movie, len(movies))
	for _, m := range movies {
		byID[m.ID] = m
	}
	result := make([]scanning.MissingFile, 0, len(files))
	movie := string(rootfolder.MediaKindMovie)
	for _, file := range files {
		since := file.MissingSince.UTC()
		item := scanning.MissingFile{Id: strconv.FormatInt(file.ID, 10), RootId: file.RootFolderID, Path: file.Path, ItemId: strconv.FormatInt(file.ItemID, 10),
			SizeBytes: file.SizeBytes, MissingSince: since, DeleteAfter: since.Add(grace), MediaKind: &movie}
		if m := byID[file.ItemID]; m != nil {
			item.Title, item.Year = m.Title, m.Year
		}
		result = append(result, item)
	}
	return result, nil
}

func (Scanner) DeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, owner int64, reason string) (func() error, error) {
	return MovieDeletedNotice(ctx, tx, file, owner, reason)
}

func (Scanner) PublishFiles(ctx context.Context, tx *store.Tx, id int64) error {
	return PublishFiles(ctx, tx, id)
}
