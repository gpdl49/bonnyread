package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatadoc"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

var ErrMovieRevalidationStale = errors.New("movie metadata changed during revalidation")

const MovieRefreshedEvent = "catalog.movie_refreshed"

type MovieRefreshDelta struct {
	Type          string `json:"type"`
	ItemID        int64  `json:"itemId,string"`
	TitleID       int64  `json:"titleId,string"`
	MovieUpdated  bool   `json:"movieUpdated"`
	NamingChanged bool   `json:"namingChanged,omitempty"`
}

// MovieMetadataID returns the active provider identity of a library movie.
func MovieMetadataID(ctx context.Context, db *store.Store, itemID int64) (*ent.ExternalID, error) {
	return db.Catalog.ExternalID.Query().Where(metadatarepo.LibraryMovieIDs(), externalid.ItemIDEQ(itemID)).Only(ctx)
}

// ApplyMovieMetadata commits the document, fields, event and schedule together.
// A nil movie is the provider's not-found verdict. The library stays in place
// and its metadata refresh stops.
func ApplyMovieMetadata(ctx context.Context, db *store.Store, root *ent.MetadataRefresh, movie *tmdb.Movie,
	doc metadatarepo.MetadataDocInput, revalidated *ent.MetadataDoc, finish metadatarepo.RefreshOutcome, wake func(context.Context, *store.Tx, int64) error) (changed bool, saved *ent.MetadataRefresh, err error) {
	var projection json.RawMessage
	if movie != nil {
		projection, err = json.Marshal(movieDisplay{
			OriginalTitle: movie.OriginalTitle, OriginalLanguage: movie.OriginalLanguage, Overview: movie.Overview, Tagline: movie.Tagline,
			ImagePaths: movie.ImagePaths, Images: movie.Images, Rating: movie.Rating, ReleaseDate: movie.ReleaseDate, ReleaseDates: movie.ReleaseDates.Results,
		})
		if err != nil {
			return false, nil, err
		}
	}
	err = db.Transact(ctx, func(tx *store.Tx) error {
		id, err := metadatarepo.RefreshIdentity(ctx, tx, root, finish.At)
		if errors.Is(err, metadatarepo.ErrIdentityChanged) {
			return nil
		}
		if err != nil {
			return err
		}
		if movie == nil && revalidated == nil {
			if err := metadatarepo.MarkMetadataNotFound(ctx, tx.Catalog, doc.Source, doc.Kind, doc.SourceID, finish.At); err != nil {
				return err
			}
			if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{ItemIDs: []int64{*id.ItemID}}); err != nil {
				return err
			}
			if err := metadatarepo.Tombstone(ctx, tx, id, finish.At); err != nil {
				return err
			}
			row, err := tx.Catalog.Item.Get(ctx, *id.ItemID)
			if err != nil {
				return err
			}
			return metadatarepo.IdentityIssue(ctx, tx, metadatarepo.RemovedUpstream, metadatarepo.IdentitySubject(id),
				map[string]string{"message": "Removed from TMDb", "providerId": id.Value, "kind": "movie", "title": row.Title}, finish.At)
		}
		prior, err := metadatarepo.MetadataDoc(ctx, tx.Catalog, doc.Source, doc.Kind, doc.SourceID)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		if revalidated != nil {
			if prior == nil || prior.PurgedAt != nil || prior.Status != metadatadoc.StatusOk || !prior.FetchedAt.Equal(revalidated.FetchedAt) {
				return ErrMovieRevalidationStale
			}
			if err := metadatarepo.TouchMetadataDoc(ctx, tx.Catalog, doc.Source, doc.Kind, doc.SourceID, doc.FetchedAt, doc.HardMaxAge, true); err != nil {
				return err
			}
			saved, err = metadatarepo.FinishRefresh(ctx, tx.Catalog, root.ID, finish)
			return err
		}
		changed = prior == nil || prior.PurgedAt != nil || prior.Status != metadatadoc.StatusOk || !bytes.Equal(prior.DocHash, doc.Hash)
		if changed {
			if err := applyMovieFields(ctx, tx, *root.ItemID, movie, prior, projection); err != nil {
				return err
			}
			if wake != nil {
				if err := wake(ctx, tx, *root.ItemID); err != nil {
					return err
				}
			}
		}
		if err := metadatarepo.PutMetadataDoc(ctx, tx.Catalog, doc); err != nil {
			return err
		}
		saved, err = metadatarepo.FinishRefresh(ctx, tx.Catalog, root.ID, finish)
		return err
	})
	return changed, saved, err
}

// movieDisplay contains only provider-owned fields. Core searchable fields
// live on Item, and the document retains the rest of the source record.
type movieDisplay struct {
	OriginalTitle    string `json:"original_title"`
	OriginalLanguage string `json:"original_language,omitempty"`
	Overview         string `json:"overview"`
	Tagline          string `json:"tagline"`
	tmdb.ImagePaths
	tmdb.Rating
	Images       tmdb.Images            `json:"images"`
	ReleaseDate  string                 `json:"release_date,omitempty"`
	ReleaseDates []tmdb.CountryReleases `json:"release_dates"`
}

func applyMovieFields(ctx context.Context, tx *store.Tx, itemID int64, movie *tmdb.Movie, prior *ent.MetadataDoc, projection json.RawMessage) error {
	row, err := tx.Catalog.Item.Get(ctx, itemID)
	if err != nil {
		return err
	}
	owner, err := tx.Catalog.Title.Query().Where(title.ItemIDEQ(itemID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	var previous tmdb.Movie
	if prior != nil {
		if err := json.Unmarshal(prior.Doc, &previous); err != nil {
			return err
		}
	}
	// Only a disk import can initially supply a local title or year.
	var adopted bool
	if previous.Title == "" && owner != nil {
		adopted, err = tx.Catalog.Intent.Query().Where(intent.TitleIDEQ(owner.ID), intent.OriginEQ(intent.OriginDiskImport)).Exist(ctx)
		if err != nil {
			return err
		}
	}
	update := row.Update().SetTmdbMetadata(projection).SetCatalogState(item.CatalogStateComplete)
	name := strings.TrimSpace(movie.Title)
	cleanName := catalogrow.CleanTitle(name)
	titleMatches := row.CleanTitle == catalogrow.CleanTitle(previous.Title)
	if previous.Title == "" {
		titleMatches = !adopted || row.CleanTitle == cleanName
	}
	namingChanged := titleMatches && name != row.Title
	if titleMatches {
		update.SetTitle(name).SetCleanTitle(cleanName)
	}
	if release, err := time.Parse(time.DateOnly, movie.ReleaseDate); err == nil && release.Year() > 0 {
		releaseMatches := row.ReleaseAt == nil || row.ReleaseAt.UTC().Format(time.DateOnly) == previous.ReleaseDate
		if row.ReleaseAt != nil && row.ReleasePrecision == item.ReleasePrecisionYear {
			if previous.Title == "" {
				releaseMatches = !adopted || row.ReleaseAt.Year() == release.Year()
			} else {
				releaseMatches = row.ReleaseAt.Year() == previous.Year() || row.ReleaseAt.Year() == release.Year()
			}
		}
		if releaseMatches {
			namingChanged = namingChanged || row.ReleaseAt == nil || row.ReleaseAt.Year() != release.Year()
			update.SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionDay)
		}
	}
	// Older rows may already have a locally supplied runtime. A known
	// provider value is safe to replace when it still matches the row.
	if movie.Runtime > 0 && (row.RuntimeMin == nil || *row.RuntimeMin == previous.Runtime) {
		update.SetRuntimeMin(movie.Runtime)
	}
	if err := update.Exec(ctx); err != nil {
		return err
	}
	if imdb := movieIMDbID(*movie); imdb != "" {
		id := tx.Catalog.ExternalID.Query().Where(externalid.ItemIDEQ(itemID), externalid.ProviderEQ("imdb"),
			externalid.NamespaceEQ("title"), externalid.ValueEQ(imdb), externalid.StateEQ(externalid.StateActive))
		had, err := id.Clone().Exist(ctx)
		if err != nil {
			return err
		}
		if err := refreshIMDbID(ctx, tx, itemID, imdb, previous); err != nil {
			return err
		}
		if err := addMovieExternalIDs(ctx, tx, itemID, movieExternalIDs([]string{"imdb:" + imdb})); err != nil {
			return err
		}
		if !had {
			added, err := id.Exist(ctx)
			if err != nil {
				return err
			}
			namingChanged = namingChanged || added
		}
	}
	if owner == nil {
		return nil
	}
	return tx.Publish(ctx, "movie", MovieRefreshedEvent, MovieRefreshDelta{
		Type: MovieRefreshedEvent, TitleID: owner.ID, ItemID: itemID, MovieUpdated: true, NamingChanged: namingChanged,
	})
}

func refreshIMDbID(ctx context.Context, tx *store.Tx, itemID int64, imdb string, previous tmdb.Movie) error {
	old := movieIMDbID(previous)
	if old == "" || old == imdb {
		return nil
	}
	taken, err := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("imdb"), externalid.NamespaceEQ("title"),
		externalid.ValueEQ(imdb)).Exist(ctx)
	if err != nil || taken {
		return err
	}
	_, err = tx.Catalog.ExternalID.Update().Where(externalid.ItemIDEQ(itemID), externalid.ProviderEQ("imdb"),
		externalid.NamespaceEQ("title"), externalid.ValueEQ(old), externalid.StateEQ(externalid.StateActive)).
		SetState(externalid.StateMerged).SetMergedIntoValue(imdb).Save(ctx)
	return err
}

func movieIMDbID(movie tmdb.Movie) string {
	if id := libraryadoption.ExternalID("imdb:" + movie.ExternalIDs.IMDbID); id != "" {
		return strings.TrimPrefix(id, "imdb:")
	}
	return strings.TrimPrefix(libraryadoption.ExternalID("imdb:"+movie.IMDbID), "imdb:")
}
