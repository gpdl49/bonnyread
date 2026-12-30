package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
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
	if !json.Valid(in.Doc) {
		return errors.New("metadata document is not valid JSON")
	}
	fetched := in.FetchedAt.UTC()
	expires := hardExpiry(fetched, in.HardMaxAge)
	return repo.db.Transact(ctx, func(tx *store.Tx) error {
		update := tx.Catalog.MetadataDoc.Update().Where(docRef(in.Source, in.Kind, in.SourceID)).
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
		return tx.Catalog.MetadataDoc.Create().
			SetSource(metadatadoc.Source(in.Source)).SetKind(metadatadoc.Kind(in.Kind)).SetSourceID(in.SourceID).
			SetDoc(in.Doc).SetDocHash(in.Hash).SetFetchedAt(fetched).SetNillableHardExpiresAt(expires).
			SetNillableEtag(optionalString(in.ETag)).SetNillableLastModified(optionalString(in.LastModified)).
			Exec(ctx)
	})
}

// TouchMetadataDoc records a 304 for a cached document without re-parsing it
// (MET-068). fetched_at always moves; the terms clock moves only when the
// source itself answered, not an intermediate cache. A purged document has no
// validators, so it is never revalidated into place.
func (repo *Repository) TouchMetadataDoc(ctx context.Context, source, kind, sourceID string, at time.Time,
	hardMaxAge time.Duration, sourceAnswered bool) error {
	at = at.UTC()
	update := repo.db.Catalog.MetadataDoc.Update().Where(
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
	return repo.db.Catalog.MetadataDoc.Query().Where(metadatadoc.SourceEQ(metadatadoc.Source(source)),
		metadatadoc.KindEQ(metadatadoc.Kind(kind)), metadatadoc.SourceIDEQ(sourceID)).Only(ctx)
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
	root, err := repo.db.Catalog.MetadataRefresh.Get(ctx, refreshID)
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
	ids, err := repo.db.Catalog.ExternalID.Query().Where(owner).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		deps = append(deps, docRef(id.Provider, docKind(id.Provider, id.Namespace), id.Value))
	}
	first, err := repo.db.Catalog.MetadataDoc.Query().
		Where(metadatadoc.Or(deps...), metadatadoc.HardExpiresAtNotNil()).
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
	purge MetadataPurgeFunc) ([]PurgedMetadataDoc, error) {
	now = now.UTC()
	expired, err := repo.db.Catalog.MetadataDoc.Query().Where(metadatadoc.SourceEQ(metadatadoc.Source(source)),
		metadatadoc.HardExpiresAtLT(now), metadatadoc.PurgedAtIsNil()).
		Order(ent.Asc(metadatadoc.FieldHardExpiresAt), ent.Asc(metadatadoc.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	var purged []PurgedMetadataDoc
	for _, doc := range expired {
		kept, images, err := purge(doc.Doc)
		if err != nil {
			return purged, fmt.Errorf("purge %s %s %s: %w", source, doc.Kind, doc.SourceID, err)
		}
		n, err := repo.db.Catalog.MetadataDoc.Update().Where(metadatadoc.IDEQ(doc.ID), metadatadoc.PurgedAtIsNil(),
			metadatadoc.HardExpiresAtLT(now)).
			SetDoc(kept).ClearDocHash().ClearEtag().ClearLastModified().SetPurgedAt(now).Save(ctx)
		if err != nil {
			return purged, err
		}
		if n == 0 { // refreshed meanwhile
			continue
		}
		purged = append(purged, PurgedMetadataDoc{Kind: doc.Kind.String(), SourceID: doc.SourceID, Images: images})
	}
	// Roots past their deadline depend on purged data: refresh them now.
	_, err = repo.db.Catalog.MetadataRefresh.Update().Where(metadatarefresh.TermsDeadlineLT(now),
		metadatarefresh.Or(metadatarefresh.NextDueAtIsNil(), metadatarefresh.NextDueAtGT(now))).
		SetNextDueAt(now).Save(ctx)
	return purged, err
}

// CountPurgedMetadataDocs counts documents of source that are still purged,
// that is purged and not yet restored by a full refresh.
func (repo *Repository) CountPurgedMetadataDocs(ctx context.Context, source string) (int, error) {
	return repo.db.Catalog.MetadataDoc.Query().Where(metadatadoc.SourceEQ(metadatadoc.Source(source)),
		metadatadoc.PurgedAtNotNil()).Count(ctx)
}
