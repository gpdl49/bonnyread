package evaluation

import (
	"context"
	"time"

	cfeval "github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/simulate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
)

// DraftScore identifies a stored custom format in an unsaved profile.
type DraftScore struct {
	FormatID int64
	Score    int
}

// CompileDraftProfile compiles unsaved profile edits for a domain. Draft
// scores apply to every domain, as local profile scores do; the scored
// formats' conditions are filtered to the domain (PRF-083).
func CompileDraftProfile(ctx context.Context, engine releaseparser.Engine, client *ent.Client, profile evaluate.Profile, formatScores []DraftScore, domain string) (*evaluate.Compiled, []cfeval.Problem, error) {
	ids := make([]int64, 0, len(formatScores))
	byID := map[int64]int{}
	for _, s := range formatScores {
		if s.Score != 0 {
			ids = append(ids, s.FormatID)
			byID[s.FormatID] = s.Score
		}
	}
	rows, err := client.CustomFormat.Query().Where(customformat.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	scores := map[string]int{}
	formats := make([]cfeval.Format, 0, len(rows))
	for _, row := range rows {
		conditions, err := DomainConditions(ctx, client, row.ID, domain)
		if err != nil {
			return nil, nil, err
		}
		scores[row.Name] = byID[row.ID]
		formats = append(formats, cfeval.Format{Name: row.Name, Conditions: conditions})
	}
	profile.Scores = scores
	return evaluate.Compile(engine, profile, formats, nil)
}

// Simulate runs the shared evaluator with the same interactive options as live tests.
func Simulate(ctx context.Context, engine releaseparser.Engine, compiled *evaluate.Compiled, domain string,
	releases []evaluate.Release, target *evaluate.Target, propers evaluate.Propers) ([]simulate.Row, error) {
	opt := evaluate.Options{Mode: evaluate.Interactive, Explain: true, Propers: propers, Now: time.Now()}
	return simulate.Run(ctx, engine, compiled, domain, releases, target, opt)
}
