package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatadoc"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// TermsRefreshMargin is how long before a terms deadline the planner must
// have refreshed a root (MET-065, MET-073).
const TermsRefreshMargin = 7 * 24 * time.Hour

// MetadataDocInput is one normalised document to cache (MET-063).
type MetadataDocInput struct {
	Source, Kind, SourceID string
	Doc                    json.RawMessage
	Hash                   []byte
	FetchedAt              time.Time
	// HardMaxAge is the source's terms limit; zero means none (MET-064).
	HardMaxAge         time.Duration
	ETag, LastModified string
}

func hardExpiry(fetchedAt time.Time, maxAge time.Duration) *time.Time {
	if maxAge <= 0 {
		return nil
	}
	expires := fetchedAt.Add(maxAge).UTC()
	return &expires
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// PutMetadataDoc stores or replaces a fetched document. A full fetch clears a
// previous terms purge.
func (repo *Repository) PutMetadataDoc(ctx context.Context, in MetadataDocInput) error {
	return repo.db.Transact(ctx, func(tx *store.Tx) error {
		return PutMetadataDoc(ctx, tx.Catalog, in)
	})
}

// PutMetadataDoc writes a fetched document with the caller's catalog changes.
func PutMetadataDoc(ctx context.Context, client *ent.Client, in MetadataDocInput) error {
	if !json.Valid(in.Doc) {
		return errors.New("metadata document is not valid JSON")
	}
	fetched := in.FetchedAt.UTC()
	expires := hardExpiry(fetched, in.HardMaxAge)
	update := client.MetadataDoc.Update().Where(docRef(in.Source, in.Kind, in.SourceID)).
		SetDoc(in.Doc).SetDocHash(in.Hash).SetFetchedAt(fetched).
		SetStatus(metadatadoc.StatusOk).ClearPurgedAt().ClearRedirectSource().ClearRedirectKind().ClearRedirectID()
	if expires == nil {
		update.ClearHardExpiresAt()
	} else {
		update.SetHardExpiresAt(*expires)
	}
	if in.ETag == "" {
		update.ClearEtag()
	} else {
		update.SetEtag(in.ETag)
	}
	if in.LastModified == "" {
		update.ClearLastModified()
	} else {
		update.SetLastModified(in.LastModified)
	}
	n, err := update.Save(ctx)
	if err != nil || n > 0 {
		return err
	}
	return client.MetadataDoc.Create().
		SetSource(metadatadoc.Source(in.Source)).SetKind(metadatadoc.Kind(in.Kind)).SetSourceID(in.SourceID).
		SetDoc(in.Doc).SetDocHash(in.Hash).SetFetchedAt(fetched).SetNillableHardExpiresAt(expires).
		SetNillableEtag(optionalString(in.ETag)).SetNillableLastModified(optionalString(in.LastModified)).
		Exec(ctx)
}

// TouchMetadataDoc records a 304 for a cached document without re-parsing it
// (MET-068). fetched_at always moves; the terms clock moves only when the
// source itself answered, not an intermediate cache. A purged document has no
// validators, so it is never revalidated into place.
func (repo *Repository) TouchMetadataDoc(ctx context.Context, source, kind, sourceID string, at time.Time,
	hardMaxAge time.Duration, sourceAnswered bool) error {
	return TouchMetadataDoc(ctx, repo.db.Catalog, source, kind, sourceID, at, hardMaxAge, sourceAnswered)
}

// TouchMetadataDoc records a revalidation with the caller's catalog client.
func TouchMetadataDoc(ctx context.Context, client *ent.Client, source, kind, sourceID string, at time.Time,
	hardMaxAge time.Duration, sourceAnswered bool) error {
	at = at.UTC()
	update := client.MetadataDoc.Update().Where(
		metadatadoc.SourceEQ(metadatadoc.Source(source)), metadatadoc.KindEQ(metadatadoc.Kind(kind)),
		metadatadoc.SourceIDEQ(sourceID), metadatadoc.PurgedAtIsNil()).SetFetchedAt(at)
	if sourceAnswered {
		update.SetNillableHardExpiresAt(hardExpiry(at, hardMaxAge))
	}
	n, err := update.Save(ctx)
	if err == nil && n == 0 {
		return &ent.NotFoundError{}
	}
	return err
}

// MetadataDoc returns one cached document.
func (repo *Repository) MetadataDoc(ctx context.Context, source, kind, sourceID string) (*ent.MetadataDoc, error) {
	return MetadataDoc(ctx, repo.db.Catalog, source, kind, sourceID)
}

// MetadataDoc reads a cached document with the caller's catalog client.
func MetadataDoc(ctx context.Context, client *ent.Client, source, kind, sourceID string) (*ent.MetadataDoc, error) {
	return client.MetadataDoc.Query().Where(docRef(source, kind, sourceID)).Only(ctx)
}

// MarkMetadataNotFound retains the cached data and records the missing ID
// for the catalog repair workflow. It never changes the library entry.
func MarkMetadataNotFound(ctx context.Context, client *ent.Client, source, kind, id string, at time.Time) error {
	n, err := client.MetadataDoc.Update().Where(docRef(source, kind, id)).
		SetStatus(metadatadoc.StatusNotFound).ClearEtag().ClearLastModified().Save(ctx)
	if err != nil || n != 0 {
		return err
	}
	return client.MetadataDoc.Create().SetSource(metadatadoc.Source(source)).SetKind(metadatadoc.Kind(kind)).
		SetSourceID(id).SetStatus(metadatadoc.StatusNotFound).SetFetchedAt(at).SetDoc(json.RawMessage(`{}`)).Exec(ctx)
}

// docKind maps an ExternalID namespace to a document kind.
func docKind(provider, namespace string) string {
	if provider == "tmdb" && namespace == "tv" {
		return "series"
	}
	return namespace
}

// RefreshTermsDeadline sets a refresh root's terms_deadline to the earliest
// hard expiry of the documents it depends on: its own document and the
// documents of its owner's active external IDs. next_due_at is pulled in to
// terms_deadline − 7 days when it is later (MET-065, MET-073).
func (repo *Repository) RefreshTermsDeadline(ctx context.Context, refreshID int64) (*ent.MetadataRefresh, error) {
	return refreshTermsDeadline(ctx, repo.db.Catalog, refreshID)
}

func refreshTermsDeadline(ctx context.Context, client *ent.Client, refreshID int64) (*ent.MetadataRefresh, error) {
	root, err := client.MetadataRefresh.Get(ctx, refreshID)
	if err != nil {
		return nil, err
	}
	deps := []predicate.MetadataDoc{docRef(root.RootSource, root.RootKind, root.RootID)}
	owner := externalid.StateEQ(externalid.StateActive)
	if root.EntityID != nil {
		owner = externalid.And(owner, externalid.EntityIDEQ(*root.EntityID))
	} else if root.ItemID != nil {
		owner = externalid.And(owner, externalid.ItemIDEQ(*root.ItemID))
	}
	ids, err := client.ExternalID.Query().Where(owner).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		deps = append(deps, docRef(id.Provider, docKind(id.Provider, id.Namespace), id.Value))
	}
	first, err := client.MetadataDoc.Query().
		Where(metadatadoc.Or(deps...), metadatadoc.HardExpiresAtNotNil(), metadatadoc.PurgedAtIsNil()).
		Order(ent.Asc(metadatadoc.FieldHardExpiresAt)).First(ctx)
	update := root.Update()
	switch {
	case ent.IsNotFound(err):
		update.ClearTermsDeadline()
	case err != nil:
		return nil, err
	default:
		deadline := first.HardExpiresAt.UTC()
		update.SetTermsDeadline(deadline)
		if latest := deadline.Add(-TermsRefreshMargin); root.NextDueAt == nil || root.NextDueAt.After(latest) {
			update.SetNextDueAt(latest)
		}
	}
	return update.Save(ctx)
}

func docRef(source, kind, id string) predicate.MetadataDoc {
	if metadatadoc.SourceValidator(metadatadoc.Source(source)) != nil ||
		metadatadoc.KindValidator(metadatadoc.Kind(kind)) != nil {
		return metadatadoc.IDEQ(0)
	}
	return metadatadoc.And(metadatadoc.SourceEQ(metadatadoc.Source(source)),
		metadatadoc.KindEQ(metadatadoc.Kind(kind)), metadatadoc.SourceIDEQ(id))
}

// PurgedMetadataDoc is one document a terms purge cleared.
type PurgedMetadataDoc struct {
	Kind, SourceID string
	// Images are the image paths the document referenced before the purge,
	// for eviction from the media-cover cache.
	Images []string
}

// MetadataPurgeFunc strips purgeable fields from a document and returns the
// kept document and the image paths it referenced.
type MetadataPurgeFunc func(doc json.RawMessage) (kept json.RawMessage, images []string, err error)

// PurgeExpiredMetadataDocs applies purge to every unpurged document of source
// whose hard expiry has passed (MET-066). The validators and hash are cleared
// so the next refresh fetches in full and re-applies the restored fields, and
// so related refresh roots become due now. Each document is purged in its own
// transaction; a failure stops the sweep and returns what it has purged.
func (repo *Repository) PurgeExpiredMetadataDocs(ctx context.Context, source string, now time.Time,
	purge MetadataPurgeFunc, evictImages bool) ([]PurgedMetadataDoc, error) {
	now = now.UTC()
	expired, err := repo.db.Catalog.MetadataDoc.Query().Where(metadatadoc.SourceEQ(metadatadoc.Source(source)),
		metadatadoc.HardExpiresAtLTE(now), metadatadoc.PurgedAtIsNil()).
		Order(ent.Asc(metadatadoc.FieldHardExpiresAt), ent.Asc(metadatadoc.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	var purged []PurgedMetadataDoc
	for _, doc := range expired {
		stripped, ok, err := repo.purgeDoc(ctx, doc.ID, now, purge, evictImages)
		if err != nil {
			return purged, fmt.Errorf("purge %s %s %s: %w", source, doc.Kind, doc.SourceID, err)
		}
		if ok {
			purged = append(purged, stripped)
		}
	}
	if len(purged) == 0 {
		return nil, nil
	}
	// Roots past their deadline depend on purged data: refresh them now.
	_, err = repo.db.Catalog.MetadataRefresh.Update().Where(metadatarefresh.TermsDeadlineLTE(now),
		metadatarefresh.Or(metadatarefresh.NextDueAtIsNil(), metadatarefresh.NextDueAtGT(now))).
		SetNextDueAt(now).Save(ctx)
	return purged, err
}

func (repo *Repository) purgeDoc(ctx context.Context, id int64, now time.Time, purge MetadataPurgeFunc, evictImages bool) (out PurgedMetadataDoc, purged bool, err error) {
	err = repo.db.Transact(ctx, func(tx *store.Tx) error {
		doc, err := tx.Catalog.MetadataDoc.Query().Where(metadatadoc.IDEQ(id), metadatadoc.PurgedAtIsNil(),
			metadatadoc.HardExpiresAtLTE(now)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil // refreshed or purged meanwhile
		}
		if err != nil {
			return err
		}
		kept, images, err := purge(doc.Doc)
		if err != nil {
			return err
		}
		// Movie display fields are copied into Item in the same transaction
		// as their source document. TV's TMDb enrichment is document-only.
		if doc.Source == metadatadoc.SourceTmdb && doc.Kind == metadatadoc.KindMovie {
			projectionImages, err := purgeMovieProjection(ctx, tx, doc.SourceID, purge)
			if err != nil {
				return err
			}
			images = append(images, projectionImages...)
		}
		pending := append(slices.Clone(doc.PendingImageEvictions), images...)
		slices.Sort(pending)
		update := doc.Update().SetDoc(kept).ClearDocHash().ClearEtag().ClearLastModified().SetPurgedAt(now)
		if evictImages && len(pending) != 0 {
			update.SetPendingImageEvictions(slices.Compact(pending))
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		purged = true
		out = PurgedMetadataDoc{Kind: doc.Kind.String(), SourceID: doc.SourceID, Images: images}
		return nil
	})
	return out, purged, err
}

func purgeMovieProjection(ctx context.Context, tx *store.Tx, sourceID string, purge MetadataPurgeFunc) ([]string, error) {
	id, err := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("tmdb"), externalid.NamespaceEQ("movie"),
		externalid.ValueEQ(sourceID), externalid.ItemIDNotNil()).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row, err := tx.Catalog.Item.Query().Where(item.IDEQ(*id.ItemID), item.TmdbMetadataNotNil()).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	kept, images, err := purge(row.TmdbMetadata)
	if err != nil {
		return nil, err
	}
	return images, row.Update().SetTmdbMetadata(kept).Exec(ctx)
}

// PendingImageEvictions returns durable work for the cover cache.
func (repo *Repository) PendingImageEvictions(ctx context.Context, source string) ([]*ent.MetadataDoc, error) {
	return repo.db.Catalog.MetadataDoc.Query().Where(metadatadoc.SourceEQ(metadatadoc.Source(source)),
		metadatadoc.PendingImageEvictionsNotNil()).All(ctx)
}

// AcknowledgeImageEvictions clears only the batch that was processed. A
// concurrent purge can append paths while the evictor accesses the cache.
func (repo *Repository) AcknowledgeImageEvictions(ctx context.Context, batch *ent.MetadataDoc) error {
	return repo.db.Transact(ctx, func(tx *store.Tx) error {
		current, err := tx.Catalog.MetadataDoc.Get(ctx, batch.ID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil || !slices.Equal(current.PendingImageEvictions, batch.PendingImageEvictions) ||
			!current.UpdatedAt.Equal(batch.UpdatedAt) {
			return err
		}
		return current.Update().ClearPendingImageEvictions().Exec(ctx)
	})
}

// CountPurgedMetadataDocs counts documents of source that are still purged,
// that is purged and not yet restored by a full refresh.
func (repo *Repository) CountPurgedMetadataDocs(ctx context.Context, source string) (int, error) {
	return repo.db.Catalog.MetadataDoc.Query().Where(metadatadoc.SourceEQ(metadatadoc.Source(source)),
		metadatadoc.PurgedAtNotNil()).Count(ctx)
}
