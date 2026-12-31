package movie

import (
	"encoding/json"
	"os"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Evaluation is the snapshot one movie slot is evaluated against
// (EVL-002): the compiled profile, the holders and the blocklist are read
// once, before any release is evaluated.
type Evaluation struct {
	engine            releaseparser.Engine
	torrentConfigured bool
	Profile           *ent.QualityProfile
	Compiled          *evaluate.Compiled
	Target            evaluate.Target
	options           evaluate.Options
	libraryGen        int64
	profileGen        int64
}

// LoadEvaluation reads the movie's slot profile, its formats, holders
// and the blocklist.
func LoadEvaluation(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *catalogrow.Movie, mode evaluate.Mode) (*Evaluation, error) {
	now := time.Now()
	engine = releaseparser.FeedEngine(ctx, engine)
	e := &Evaluation{engine: engine, options: evaluate.Options{
		Mode: mode, Explain: mode == evaluate.Interactive, Propers: evaluate.PreferAndUpgrade, Now: now,
	}}
	var err error
	if e.libraryGen, err = evaluation.Generation(ctx, client, "items", "activity"); err != nil {
		return nil, err
	}
	if e.profileGen, err = evaluation.ProfileGeneration(ctx, client); err != nil {
		return nil, err
	}
	e.Target, err = movieEvaluationIdentity(ctx, client, movie, movie.Monitored)
	if err != nil {
		return nil, err
	}
	// The TitleSlot holds the profile binding (DOM-043, PRF-084). A movie
	// that is not projected yet reads the legacy slot link.
	slot, err := moviecatalog.Slot(ctx, client, movie)
	if err != nil {
		return nil, err
	}
	monitored := movie.Monitored
	var profileID int64
	var placement *ent.TitleSlot
	if slot != nil {
		placement = slot.Edges.TitleSlot
		profileID, monitored = slot.Edges.TitleSlot.QualityProfileID, slot.Monitored
	} else {
		link, err := client.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie), slotprofile.SlotEQ(movie.Slot)).Only(ctx)
		if ent.IsNotFound(err) {
			return e, nil
		}
		if err != nil {
			return nil, err
		}
		profileID = link.QualityProfileID
	}
	e.Profile, err = client.QualityProfile.Get(ctx, profileID)
	if ent.IsNotFound(err) {
		return e, nil
	}
	if err != nil {
		return nil, err
	}
	e.Target.Delay, err = LoadDelayPolicy(ctx, client, movie.Slot, e.Profile, placement)
	if err != nil {
		return nil, err
	}
	if e.options.Propers, err = profiles.LoadPropers(ctx, client, mediasettings.MediaKindMovie); err != nil {
		return nil, err
	}
	if e.Compiled, err = CompileProfile(ctx, engine, client, e.Profile); err != nil {
		return nil, err
	}
	e.Target.Monitored = monitored
	if e.Target, err = evaluationHolders(ctx, engine, client, movie, e.Target, now); err != nil {
		return nil, err
	}
	return e, nil
}

func loadEvaluationSnapshot(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *catalogrow.Movie, mode evaluate.Mode) (*Evaluation, error) {
	return evaluation.ReadSnapshot(ctx, client, func(snapshot *ent.Client) (*Evaluation, error) {
		return LoadEvaluation(ctx, engine, snapshot, movie, mode)
	})
}

// CompileProfile resolves the profile's scores for the movie domain through
// the fallback chain [movie, *] (PRF-082) and compiles only the scored
// formats (EVL-049).
func CompileProfile(ctx context.Context, engine releaseparser.Engine, client *ent.Client, row *ent.QualityProfile) (*evaluate.Compiled, error) {
	return evaluation.CompileProfileForDomain(ctx, engine, client, row, "movie")
}

// EvaluationTarget loads the holders (EVL-061), the blocklist (EVL-058) and the
// imported release identities of the movie.
func EvaluationTarget(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *catalogrow.Movie, monitored bool, now time.Time) (evaluate.Target, error) {
	target, err := movieEvaluationIdentity(ctx, client, movie, monitored)
	if err != nil {
		return target, err
	}
	return evaluationHolders(ctx, engine, client, movie, target, now)
}

func movieEvaluationIdentity(ctx context.Context, client *ent.Client, movie *catalogrow.Movie, monitored bool) (evaluate.Target, error) {
	aliases, err := client.AltTitle.Query().Where(alttitle.ItemIDEQ(movie.ID),
		alttitle.UsageIn(alttitle.UsageParse, alttitle.UsageAll)).Select(alttitle.FieldTitle).Strings(ctx)
	var metadata struct {
		OriginalLanguage string `json:"original_language"`
	}
	_ = json.Unmarshal(movie.TMDbMetadata, &metadata)
	return evaluate.Target{Item: facts.Item{OriginalLanguage: metadata.OriginalLanguage}, MovieTitle: movie.Title, MovieYear: movie.Year, Monitored: monitored,
		MovieAliases: aliases, MovieExternalIDs: movie.ExternalIds}, err
}

func evaluationHolders(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *catalogrow.Movie,
	target evaluate.Target, now time.Time) (evaluate.Target, error) {
	// The movie's downloads are its ItemSlot's targets (D20, DLD-048).
	targets, err := client.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(movie.ItemSlotID),
		downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded)).
		WithDownload().Order(downloadtarget.ByDownloadID()).All(ctx)
	if err != nil {
		return target, err
	}
	imported := map[downloads.BlockKey]bool{}
	importedReleases := map[int64]*ent.Download{} // library file → release
	for _, t := range targets {
		d := t.Edges.Download
		switch {
		case d.Phase == download.PhaseImported:
			imported[downloads.BlockIdentity(d.ReleaseID, "")] = true
			if t.MediaFileID != nil {
				importedReleases[*t.MediaFileID] = d
			}
		case t.Outcome == downloadtarget.OutcomePending && !downloadrow.DownloadTerminal(d.Phase):
			// InFlight: a pending target of a non-terminal Download;
			// import_blocked counts (EVL-061).
			holder := evaluate.NewIncumbent(engine, "movie", evaluate.InFlight, d.ID, d.ReleaseTitle, time.Time{}, target.Item)
			importing.ApplyDownloadEvidence(&holder, d, now)
			target.Incumbents = append(target.Incumbents, holder)
		}
	}
	files, err := catalogrow.MovieFilesOf(ctx, client, movie.ID)
	if err != nil {
		return target, err
	}
	for _, f := range files {
		row := importedReleases[f.ID]
		name := strings.TrimSuffix(filepath.Base(f.Path), filepath.Ext(f.Path))
		if row != nil {
			name = row.ReleaseTitle
		}
		incumbent := evaluate.NewIncumbent(engine, "movie", evaluate.File, strconv.FormatInt(f.ID, 10), name, time.Time{}, target.Item)
		if f.Quality != "" {
			// A rescan re-derived the quality of the changed file (IMP-079).
			incumbent.Quality.Quality = f.Quality
			incumbent.Facts.Quality = cond.Is(f.Quality)
		}
		importing.ApplyDownloadEvidence(&incumbent, row, now)
		evaluation.WithProbe(ctx, client, f.CatalogFile, &incumbent)
		target.Incumbents = append(target.Incumbents, incumbent)
	}
	target.Imported = func(r evaluate.Release) bool { return imported[downloads.BlockIdentity(r.ID, r.IndexerID)] }
	blocklist, err := downloads.LoadBlocklist(ctx, client, now)
	if err != nil {
		return target, err
	}
	target.Blocklisted = blocklist.Lookup
	target.RuntimeMinutes = movieRuntime(movie.RuntimeMinutes)
	target.SizeDefinitions, err = profiles.MovieSizeDefinitions(ctx, client)
	return target, err
}

func (e *Evaluation) verdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	return evaluation.ReleaseVerdict(ctx, id, indexerID, release, e.engine, e.Profile, e.Compiled, e.Target, e.options, e.libraryGen, e.profileGen, e.torrentConfigured, downloads.TorrentEvaluationTarget)
}

func (e *Evaluation) SearchVerdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	return evaluation.SearchVerdict(e.verdict(ctx, id, indexerID, release), release, e.torrentConfigured)
}

// AutomaticWanted selects movies for automatic search: no file yet, or a
// file below the linked profile's cutoff (EVL-065). A movie whose slot has
// no profile is searched only while it has no file, as before profiles.
func AutomaticWanted(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *catalogrow.Movie) (bool, error) {
	files, err := catalogrow.MovieFilesOf(ctx, client, movie.ID)
	found := len(files) > 0
	if err != nil || !found {
		return !found, err
	}
	e, err := LoadEvaluation(ctx, engine, client, movie, evaluate.Automatic)
	if err != nil || e.Compiled == nil {
		return false, err
	}
	return e.Compiled.Wanted(ctx, e.Target), nil
}

// R8 moves the movie evaluation adapter with movie acquisition.
func (e *Evaluation) record(d evaluate.Decision) *model.ReleaseEvaluation {
	return evaluation.Record(e.Profile, d)
}

func movieRuntime(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}
func movieSpaceSnapshot(ctx context.Context, catalog *ent.Client, download evaluate.Space, availableBytes func(*os.Root) (*int64, error)) ([]evaluate.Space, int64, error) {
	reserve, err := downloads.MinimumFreeBytes(ctx, catalog)
	if err != nil {
		return nil, 0, err
	}
	library := evaluate.Space{Location: "library"}
	root, err := libraryroots.DefaultMovieRoot(ctx, catalog)
	switch {
	case err == nil:
		_, library.Available = libraryroots.InspectRoot(root, availableBytes)
	case !ent.IsNotFound(err):
		return nil, 0, err
	}
	return []evaluate.Space{download, library}, reserve, nil
}
