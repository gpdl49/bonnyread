// Package tvassemble builds normalized TV snapshots from a structure authority.
//
// The TVDB client does not currently decode these fields, so its structure lacks
// the following: series overview, remote IDs, network, runtime and artwork;
// season artwork; episode overview, finale type and artwork; the text of
// episode translations (only the languages are listed); and any indication of a
// streaming release zone. TVDBAiring.StreamingZone therefore stays empty.
package tvassemble

import (
	"context"
	"errors"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// StructureAuthority decides a series' identity, seasons, episodes and numbering
// (MET-017). Enrichment sources such as TMDb must not implement it unless they
// replace TVDB as the authority (MET-018).
type StructureAuthority interface {
	Structure(ctx context.Context, series metadata.Ref) (Snapshot, error)
}

// Assembler builds snapshots from one structure authority.
type Assembler struct{ structure StructureAuthority }

func New(structure StructureAuthority) (*Assembler, error) {
	if structure == nil {
		return nil, errors.New("TV assembler requires a structure authority")
	}
	return &Assembler{structure: structure}, nil
}

func (a *Assembler) Assemble(ctx context.Context, series metadata.Ref) (Snapshot, error) {
	if series.Kind != metadata.Series || series.Source == "" || series.ID == "" {
		return Snapshot{}, errors.New("TV assembly requires a series reference")
	}
	snapshot, err := a.structure.Structure(ctx, series)
	if err != nil {
		return Snapshot{}, err
	}
	if snapshot.Series.Ref != series {
		return Snapshot{}, errors.New("TV structure did not describe the requested series")
	}
	return snapshot, nil
}

// Snapshot is one series in its authority's default order. Seasons are sorted by
// number and each season's episodes by episode number. Names are empty when the
// authority has none; Ingest then supplies fixed season and episode titles.
type Snapshot struct {
	Series  Series
	Seasons []Season
}

type Series struct {
	IMDbID           string // Optional catalog link from TMDb resolution.
	Ref              metadata.Ref
	Name             string
	Year             *int
	FirstAired       *string // Local calendar date, yyyy-MM-dd.
	OriginalCountry  string
	OriginalLanguage string
	// Status is the authority's status name, for example TVDB's
	// "Continuing", "Ended" or "Upcoming"; empty when unknown. The refresh
	// policy reads it (MET-072).
	Status    string
	Aliases   []Text
	Names     []Text
	Overviews []Text

	// Airing is the schedule from which the store derives each TVDB episode's
	// release instant. Pass it with Episode.AirDate in store.TVEpisodeInput.
	// The store rejects a dated episode whose country or local time it cannot
	// resolve. Airing is nil when the authority is not TVDB.
	Airing *metadatarepo.TVDBAiring
}

// Text is a value in one language. Language is empty when it was not supplied.
type Text struct {
	Language string
	Value    string
}

type Season struct {
	Ref      metadata.Ref
	Number   int // Zero holds the specials.
	Name     string
	Episodes []Episode
}

// Episode is identified by Ref. Its numbers can change upstream.
type Episode struct {
	Ref            metadata.Ref
	Name           string
	SeasonNumber   int
	EpisodeNumber  int
	AbsoluteNumber *int
	RuntimeMin     *int // Positive whole minutes, when supplied.

	// AirDate is the published local calendar date (yyyy-MM-dd), unchanged. The
	// release instant is separate; see Series.Airing.
	AirDate *string

	// Placement is set only for specials that the authority places.
	Placement *Placement

	TranslationLanguages []string
}

// Placement positions a special relative to the regular seasons.
type Placement struct {
	BeforeSeason  *int
	BeforeEpisode *int
	AfterSeason   *int
}
