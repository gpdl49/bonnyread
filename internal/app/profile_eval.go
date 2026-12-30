package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// movieEvaluation is the snapshot one movie slot is evaluated against
// (EVL-002): the compiled profile, the holders and the blocklist are read
// once, before any release is evaluated.
type movieEvaluation struct {
	engine            releaseparser.Engine
	torrentConfigured bool
	profile           *ent.QualityProfile
	compiled          *evaluate.Compiled
	target            evaluate.Target
	options           evaluate.Options
	libraryGen        int64
	profileGen        int64
}

// terminal download phases (EVL-061); every other phase is InFlight.
var terminalPhases = store.DownloadTerminalPhases

// loadMovieEvaluation reads the movie's slot profile, its formats, holders
// and the blocklist.
func loadMovieEvaluation(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *store.Movie, mode evaluate.Mode) (*movieEvaluation, error) {
	now := time.Now()
	e := &movieEvaluation{engine: engine, options: evaluate.Options{
		Mode: mode, Explain: mode == evaluate.Interactive, Propers: evaluate.PreferAndUpgrade, Now: now,
	}}
	var err error
	if e.libraryGen, err = evaluation.Generation(ctx, client, "items", "activity"); err != nil {
		return nil, err
	}
	if e.profileGen, err = evaluation.Generation(ctx, client, "profiles"); err != nil {
		return nil, err
	}
	e.target.MovieTitle, e.target.MovieYear = movie.Title, movie.Year
	// The TitleSlot holds the profile binding (DOM-043, PRF-084). A movie
	// that is not projected yet reads the legacy slot link.
	slot, err := movieSlot(ctx, client, movie)
	if err != nil {
		return nil, err
	}
	monitored := movie.Monitored
	var profileID int64
	if slot != nil {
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
	e.profile, err = client.QualityProfile.Get(ctx, profileID)
	if ent.IsNotFound(err) {
		return e, nil
	}
	if err != nil {
		return nil, err
	}
	e.profileGen = max(e.profileGen, e.profile.Version)
	if e.options.Propers, err = profiles.LoadPropers(ctx, client, mediasettings.MediaKindMovie); err != nil {
		return nil, err
	}
	if e.compiled, err = compileProfile(ctx, engine, client, e.profile); err != nil {
		return nil, err
	}
	if e.target, err = movieEvalTarget(ctx, engine, client, movie, monitored, now); err != nil {
		return nil, err
	}
	return e, nil
}

// compileProfile resolves the profile's scores for the movie domain through
// the fallback chain [movie, *] (PRF-082) and compiles only the scored
// formats (EVL-049).
func compileProfile(ctx context.Context, engine releaseparser.Engine, client *ent.Client, row *ent.QualityProfile) (*evaluate.Compiled, error) {
	return evaluation.CompileProfileForDomain(ctx, engine, client, row, "movie")
}

// movieEvalTarget loads the holders (EVL-061), the blocklist (EVL-058) and the
// imported release identities of the movie.
func movieEvalTarget(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *store.Movie, monitored bool, now time.Time) (evaluate.Target, error) {
	target := evaluate.Target{MovieTitle: movie.Title, MovieYear: movie.Year, Monitored: monitored}
	// The movie's downloads are its ItemSlot's targets (D20, DLD-048).
	targets, err := client.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(movie.ItemSlotID)).
		WithDownload().Order(downloadtarget.ByDownloadID()).All(ctx)
	if err != nil {
		return target, err
	}
	imported := map[blockKey]bool{}
	importedTitles := map[int64]string{} // library file → release title
	for _, t := range targets {
		d := t.Edges.Download
		switch {
		case d.Phase == download.PhaseImported:
			imported[identityOf(d.ReleaseID, "")] = true
			if t.MediaFileID != nil {
				importedTitles[*t.MediaFileID] = d.ReleaseTitle
			}
		case t.Outcome == downloadtarget.OutcomePending && !store.DownloadTerminal(d.Phase):
			// InFlight: a pending target of a non-terminal Download;
			// import_blocked counts (EVL-061).
			target.Incumbents = append(target.Incumbents,
				evaluate.NewIncumbent(engine, "movie", evaluate.InFlight, d.ID, d.ReleaseTitle, time.Time{}, facts.Item{}))
		}
	}
	files, err := store.MovieFilesOf(ctx, client, movie.ID)
	if err != nil {
		return target, err
	}
	for _, f := range files {
		name, ok := importedTitles[f.ID]
		if !ok {
			name = strings.TrimSuffix(filepath.Base(f.Path), filepath.Ext(f.Path))
		}
		incumbent := evaluate.NewIncumbent(engine, "movie", evaluate.File, strconv.FormatInt(f.ID, 10), name, time.Time{}, facts.Item{})
		if f.Quality != "" {
			// A rescan re-derived the quality of the changed file (IMP-079).
			incumbent.Quality.Quality = f.Quality
			incumbent.Facts.Quality = cond.Is(f.Quality)
		}
		withProbe(ctx, client, f.CatalogFile, &incumbent)
		target.Incumbents = append(target.Incumbents, incumbent)
	}
	target.Imported = func(r evaluate.Release) bool { return imported[identityOf(r.ID, r.IndexerID)] }
	blocklist, err := loadBlocklist(ctx, client, now)
	if err != nil {
		return target, err
	}
	target.Blocklisted = blocklist.lookup
	target.RuntimeMinutes = valueOf(movie.RuntimeMinutes)
	target.SizeDefinitions, err = profiles.MovieSizeDefinitions(ctx, client)
	return target, err
}

// verdict evaluates one release into the stored record (RSS verdicts carry
// no NZB link).
func (e *movieEvaluation) verdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	result := model.Release{ID: id, Title: release.Title, Protocol: release.Protocol, Reasons: []string{}, SizeBytes: release.Size, LibraryGeneration: e.libraryGen, ProfileGeneration: e.profileGen}
	if result.Protocol == "" {
		result.Protocol = model.ProtocolUsenet
	}
	if e.compiled == nil {
		result.Reasons = []string{evaluation.ProfileMissing}
		result.Matched = evaluate.MatchesMovie(e.engine, release.Title, e.target)
	} else {
		target := torrentEvaluationTarget(ctx, e.target, string(result.Protocol))
		d := e.compiled.Evaluate(ctx, evaluation.EvaluateRelease(id, indexerID, release), target, e.options)
		result.Matched = d.Matched
		result.Accepted = d.Verdict == evaluate.Accept
		result.Reasons = d.Reasons()
		result.Evaluation = e.record(d)
	}
	if !result.Matched && len(result.Reasons) > 0 {
		metrics.Default.ObserveUnmatchedRelease(result.Reasons[0])
	}
	if result.Protocol == model.ProtocolTorrent {
		result.Seed = seeding.PolicyFromAttributes(release.Attributes)
		if !e.torrentConfigured {
			acquisition.RejectTorrent(&result)
		}
	}
	return result
}

// searchVerdict is verdict for a search result, which also carries the NZB
// link; a usenet release without a trusted link cannot be grabbed.
func (e *movieEvaluation) searchVerdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	result := e.verdict(ctx, id, indexerID, release)
	if result.Protocol == model.ProtocolUsenet || e.torrentConfigured {
		result.NZBURL = release.Download
		if release.Download == "" {
			result.Accepted = false
			result.Reasons = append(result.Reasons, "untrusted_nzb_origin")
		}
	}
	return result
}

// automaticWanted selects movies for automatic search: no file yet, or a
// file below the linked profile's cutoff (EVL-065). A movie whose slot has
// no profile is searched only while it has no file, as before profiles.
func automaticWanted(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *store.Movie) (bool, error) {
	files, err := store.MovieFilesOf(ctx, client, movie.ID)
	found := len(files) > 0
	if err != nil || !found {
		return !found, err
	}
	e, err := loadMovieEvaluation(ctx, engine, client, movie, evaluate.Automatic)
	if err != nil || e.compiled == nil {
		return false, err
	}
	return e.compiled.Wanted(ctx, e.target), nil
}

// R8 moves the movie evaluation adapter with movie acquisition.
func (e *movieEvaluation) record(d evaluate.Decision) *model.ReleaseEvaluation {
	return evaluation.Record(e.profile, d)
}
