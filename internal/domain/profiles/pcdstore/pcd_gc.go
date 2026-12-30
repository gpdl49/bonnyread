package pcdstore

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdblob"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdtreefile"
)

// PcdGCResult counts what a collection removed.
type PcdGCResult struct {
	TreeFiles, Blobs int
}

// pcdGCChunk bounds one IN list.
const pcdGCChunk = 500

// CollectPcdGarbage removes stored PCD git objects nothing uses (PRF-018):
// database manifests of databases that no longer exist or of commits other
// than the pin, dependency manifests whose url@tag no database pins, and
// blobs no manifest lists. It locks every profile database row first, so a
// pull, which stores its tree under its database's lock, never reuses a
// blob this collection is deleting.
func (repo *Repository) CollectPcdGarbage(ctx context.Context) (PcdGCResult, error) {
	var out PcdGCResult
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		if tx.IsPostgres() {
			if _, err := tx.SQL.ExecContext(ctx, "SELECT id FROM pcd_databases ORDER BY id FOR UPDATE"); err != nil {
				return err
			}
		}
		databases, err := tx.Catalog.PcdDatabase.Query().Select(pcddatabase.FieldID, pcddatabase.FieldPinnedCommit, pcddatabase.FieldSchemaVersion).All(ctx)
		if err != nil {
			return err
		}
		pins := map[string]string{}
		tags := map[string]bool{}
		for _, d := range databases {
			pin := ""
			if d.PinnedCommit != nil {
				pin = *d.PinnedCommit
			}
			pins[strconv.FormatInt(d.ID, 10)] = pin
			if d.SchemaVersion != nil {
				tags[*d.SchemaVersion] = true
			}
		}
		type manifest struct {
			Owner    pcdtreefile.Owner `json:"owner"`
			OwnerKey string            `json:"owner_key"`
			Commit   string            `json:"commit"`
		}
		var manifests []manifest
		if err := tx.Catalog.PcdTreeFile.Query().GroupBy(pcdtreefile.FieldOwner, pcdtreefile.FieldOwnerKey, pcdtreefile.FieldCommit).Scan(ctx, &manifests); err != nil {
			return err
		}
		for _, m := range manifests {
			drop := false
			switch m.Owner {
			case pcdtreefile.OwnerDatabase:
				pin, ok := pins[m.OwnerKey]
				drop = !ok || pin != "" && pin != m.Commit
			case pcdtreefile.OwnerDependency:
				at := strings.LastIndex(m.OwnerKey, "@")
				drop = at < 0 || !tags[m.OwnerKey[at+1:]]
			}
			if !drop {
				continue
			}
			n, err := tx.Catalog.PcdTreeFile.Delete().Where(pcdtreefile.OwnerEQ(m.Owner), pcdtreefile.OwnerKey(m.OwnerKey), pcdtreefile.Commit(m.Commit)).Exec(ctx)
			if err != nil {
				return err
			}
			out.TreeFiles += n
		}
		used, err := tx.Catalog.PcdTreeFile.Query().Unique(true).Select(pcdtreefile.FieldBlobID).Strings(ctx)
		if err != nil {
			return err
		}
		all, err := tx.Catalog.PcdBlob.Query().IDs(ctx)
		if err != nil {
			return err
		}
		keep := make(map[string]bool, len(used))
		for _, id := range used {
			keep[id] = true
		}
		var orphans []string
		for _, id := range all {
			if !keep[id] {
				orphans = append(orphans, id)
			}
		}
		for chunk := range slices.Chunk(orphans, pcdGCChunk) {
			n, err := tx.Catalog.PcdBlob.Delete().Where(pcdblob.IDIn(chunk...)).Exec(ctx)
			if err != nil {
				return err
			}
			out.Blobs += n
		}
		return nil
	})
	return out, err
}
