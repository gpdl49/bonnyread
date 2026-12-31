package downloads

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestDetachedTitleHonoursSeedObligation(t *testing.T) {
	work := &SeedingAttempt{}
	rule, err := work.seedingRuleFor(t.Context(), &ent.Download{Detail: model.DownloadTitleRemoved}, new(false), &ent.TorrentClient{Removal: torrentclient.RemovalRemoveData})
	if err != nil {
		t.Fatal(err)
	}
	state := seeding.State{Unlinked: true, Ratio: 1, Obligation: model.SeedObligation{Mode: model.SeedRatioOrTime, MinRatio: 2}}
	if verdict := seeding.Evaluate(rule, state); verdict.Act {
		t.Fatalf("detached torrent is still owed seeding, got %+v", verdict)
	}
	state.Ratio = 2
	if verdict := seeding.Evaluate(rule, state); !verdict.Act || verdict.Action != seeding.ActionRemoveData {
		t.Fatalf("settled torrent should use the configured removal action, got %+v", verdict)
	}
}
