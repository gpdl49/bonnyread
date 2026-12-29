package mappings

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/animeidmap"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mappingdataset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/scenemapping"
)

// Dataset ids.
const (
	SceneDatasetID = "scene_mappings"
	FribbDatasetID = "anime_lists_fribb"
	XMLDatasetID   = "anime_list_xml"
)

// DefaultRefresh is the default refresh interval (MET-028).
const DefaultRefresh = 6 * time.Hour

// StaleAfter is the age that raises a health issue (MET-033).
const StaleAfter = 7 * 24 * time.Hour

var (
	ErrNotFound = errors.New("mapping dataset not found")
	ErrDisabled = errors.New("mapping dataset is disabled")
	// ErrVersion reports that the dataset's settings changed while it was
	// fetched; the job the change queued fetches it again.
	ErrVersion = errors.New("mapping dataset settings changed")
)

// EnsureDefaults creates the three dataset rows once. The community scene
// mapping repository has no default yet, so that dataset stays idle until an
// administrator sets its repository; the anime lists follow their upstream
// default branches.
func EnsureDefaults(ctx context.Context, catalog *ent.Client) error {
	defaults := []struct {
		id, format, repo, path, ref string
	}{
		{SceneDatasetID, FormatScene, "", "scene-mappings.json", "main"},
		{FribbDatasetID, FormatFribb, "https://github.com/Fribb/anime-lists", "anime-list-full.json", "master"},
		{XMLDatasetID, FormatXML, "https://github.com/Anime-Lists/anime-lists", "anime-list.xml", "master"},
	}
	for _, d := range defaults {
		exists, err := catalog.MappingDataset.Query().Where(mappingdataset.IDEQ(d.id)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		err = catalog.MappingDataset.Create().SetID(d.id).SetFormat(mappingdataset.Format(d.format)).
			SetRepoURL(d.repo).SetPath(d.path).SetRef(d.ref).Exec(ctx)
		if err != nil && !ent.IsConstraintError(err) { // another node created it
			return err
		}
	}
	return nil
}

// SourceOf is the fetch source of a dataset row.
func SourceOf(row *ent.MappingDataset) Source {
	s := Source{RepoURL: row.RepoURL, Path: row.Path, Ref: row.Ref}
	if !row.Follow {
		s.Commit, s.SHA256 = row.PinnedCommit, row.PinnedSha256
	}
	return s
}

// Due reports whether a dataset should be checked now.
func Due(row *ent.MappingDataset, now time.Time) bool {
	if !row.Enabled || row.RepoURL == "" {
		return false
	}
	if row.CheckedAt == nil {
		return true
	}
	return now.Sub(*row.CheckedAt) >= time.Duration(row.RefreshIntervalMin)*time.Minute
}

// Updater fetches and stores datasets.
type Updater struct {
	Store   *store.Store
	Fetcher func(context.Context) (Fetcher, error)
	Now     func() time.Time
}

// Result describes one update.
type Result struct {
	Changed bool
	Commit  string
	Records int
	Skipped int
}

func (u *Updater) now() time.Time {
	if u.Now != nil {
		return u.Now().UTC()
	}
	return time.Now().UTC()
}

// Update checks one dataset and stores a changed file (MET-028).
func (u *Updater) Update(ctx context.Context, id string) (Result, error) {
	row, err := u.Store.Catalog.MappingDataset.Get(ctx, id)
	if ent.IsNotFound(err) {
		return Result{}, ErrNotFound
	}
	if err != nil {
		return Result{}, err
	}
	if !row.Enabled {
		return Result{}, ErrDisabled
	}
	src := SourceOf(row)
	if err := src.Validate(); err != nil {
		if errors.Is(err, ErrNotConfigured) {
			return Result{}, err
		}
		return Result{}, u.fail(ctx, row, err)
	}
	fetcher, err := u.Fetcher(ctx)
	if err != nil {
		return Result{}, err
	}
	pin, err := fetcher.Resolve(ctx, src)
	if err != nil {
		return Result{}, u.fail(ctx, row, err)
	}
	if pin.Blob == row.Blob && row.Sha256 != "" && (src.SHA256 == "" || src.SHA256 == row.Sha256) {
		// Same file content: only the confirmation time and commit move.
		err := u.Store.Transact(ctx, func(tx *store.Tx) error {
			n, err := tx.Catalog.MappingDataset.Update().Where(mappingdataset.IDEQ(id), mappingdataset.VersionEQ(row.Version)).
				SetCommit(pin.Commit).SetFetchedAt(u.now()).SetCheckedAt(u.now()).SetLastError("").Save(ctx)
			if err == nil && n == 0 {
				return ErrVersion
			}
			if err != nil {
				return err
			}
			return publish(ctx, tx, id, pin.Commit)
		})
		return Result{Commit: pin.Commit, Records: row.Records}, err
	}
	file, err := fetcher.Download(ctx, src, pin)
	if err != nil {
		return Result{}, u.fail(ctx, row, err)
	}
	parsed, err := Parse(string(row.Format), file.Data)
	if err != nil {
		return Result{}, u.fail(ctx, row, err)
	}
	err = u.Store.Transact(ctx, func(tx *store.Tx) error {
		return u.store(ctx, tx, row, file, parsed)
	})
	if err != nil {
		return Result{}, err
	}
	return Result{Changed: true, Commit: file.Commit, Records: parsed.Records(), Skipped: parsed.Skipped}, nil
}

// fail records a failed check and returns err.
func (u *Updater) fail(ctx context.Context, row *ent.MappingDataset, cause error) error {
	message := cause.Error()
	if len(message) > 500 {
		message = message[:500]
	}
	err := u.Store.Transact(ctx, func(tx *store.Tx) error {
		_, err := tx.Catalog.MappingDataset.Update().Where(mappingdataset.IDEQ(row.ID), mappingdataset.VersionEQ(row.Version)).
			SetCheckedAt(u.now()).SetLastError(message).Save(ctx)
		if err != nil {
			return err
		}
		return publish(ctx, tx, row.ID, "")
	})
	return errors.Join(cause, err)
}

const insertBatch = 500

func (u *Updater) store(ctx context.Context, tx *store.Tx, row *ent.MappingDataset, file File, parsed Parsed) error {
	catalog := tx.Catalog
	update := catalog.MappingDataset.Update().Where(mappingdataset.IDEQ(row.ID), mappingdataset.VersionEQ(row.Version)).
		SetCommit(file.Commit).SetBlob(file.Blob).SetSha256(file.SHA256).SetRecords(parsed.Records()).
		SetFetchedAt(u.now()).SetCheckedAt(u.now()).SetLastError("")
	switch row.Format {
	case mappingdataset.FormatSceneMappings:
		if _, err := catalog.SceneMapping.Delete().Where(scenemapping.DatasetIDEQ(row.ID)).Exec(ctx); err != nil {
			return err
		}
		for start := 0; start < len(parsed.Scene.Mappings); start += insertBatch {
			batch := parsed.Scene.Mappings[start:min(start+insertBatch, len(parsed.Scene.Mappings))]
			creates := make([]*ent.SceneMappingCreate, len(batch))
			for i, r := range batch {
				creates[i] = sceneCreate(catalog, r).SetOrigin(scenemapping.OriginDataset).SetDatasetID(row.ID)
			}
			if err := catalog.SceneMapping.CreateBulk(creates...).Exec(ctx); err != nil {
				return err
			}
		}
		update.SetDaily(parsed.Scene.Daily)
	default:
		if _, err := catalog.AnimeIDMap.Delete().Where(animeidmap.DatasetIDEQ(row.ID)).Exec(ctx); err != nil {
			return err
		}
		for start := 0; start < len(parsed.Anime); start += insertBatch {
			batch := parsed.Anime[start:min(start+insertBatch, len(parsed.Anime))]
			creates := make([]*ent.AnimeIDMapCreate, len(batch))
			for i, r := range batch {
				c := catalog.AnimeIDMap.Create().SetDatasetID(row.ID).SetNillableTvdbID(r.TVDBID).
					SetNillableTvdbSeason(r.TVDBSeason).SetNillableEpisodeOffset(r.EpisodeOffset).
					SetNillableAnidbID(r.AniDB).SetNillableMalID(r.MAL).SetNillableAnilistID(r.AniList).SetNillableTmdbID(r.TMDB)
				if r.TMDB != nil && r.TMDBKind != "" {
					c.SetTmdbKind(animeidmap.TmdbKind(r.TMDBKind))
				}
				creates[i] = c
			}
			if err := catalog.AnimeIDMap.CreateBulk(creates...).Exec(ctx); err != nil {
				return err
			}
		}
	}
	n, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrVersion
	}
	if row.Format == mappingdataset.FormatSceneMappings {
		if err := Project(ctx, catalog); err != nil {
			return err
		}
	}
	return publish(ctx, tx, row.ID, file.Commit)
}

func sceneCreate(catalog *ent.Client, r SceneRecord) *ent.SceneMappingCreate {
	c := catalog.SceneMapping.Create().SetTvdbID(r.TVDBID).SetTitle(r.Title).SetParseTerm(r.ParseTerm).
		SetSearchTerm(r.SearchTerm).SetNillableSeason(r.Season).SetNillableSceneSeason(r.SceneSeason).
		SetFilterRegex(r.FilterRegex)
	if r.SearchMode != "" {
		c.SetSearchMode(scenemapping.SearchMode(r.SearchMode))
	}
	return c
}

func publish(ctx context.Context, tx *store.Tx, id, commit string) error {
	return tx.Publish(ctx, "health", "metadata.mappings_updated", map[string]any{
		"type": "metadata.mappings_updated", "dataset": id, "commit": commit,
	})
}

// ContributionURL is the GitHub editor link for a dataset file, from which a
// user proposes a local mapping upstream as a pull request (MET-032). It is
// empty when the dataset has no repository.
func ContributionURL(row *ent.MappingDataset) string {
	if row == nil || !ValidRepoURL(row.RepoURL) || !ValidPath(row.Path) || row.Ref == "" {
		return ""
	}
	return row.RepoURL + "/edit/" + row.Ref + "/" + strings.TrimPrefix(row.Path, "/")
}
