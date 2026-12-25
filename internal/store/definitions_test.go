package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionset"
)

func definitionPin(n int) feed.Pin {
	return feed.Pin{Commit: fmt.Sprintf("%040x", n), Tree: fmt.Sprintf("%040x", 1000+n)}
}

func syntheticDefinition(id, body string) feed.Definition {
	return feed.Validate(id, []byte(body), feed.DefaultSchemaVersion)
}

func TestDefinitionSetLifecycle(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		s := openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)
		row, err := s.EnsureDefaultDefinitionFeed(ctx)
		pcdCheck(t, err)
		again, err := s.EnsureDefaultDefinitionFeed(ctx)
		pcdCheck(t, err)
		if again.ID != row.ID || row.PinnedCommit != feed.DefaultCommit || row.PinnedTree != feed.DefaultTree || row.SchemaVersion != 11 {
			t.Fatalf("default feed = %+v", row)
		}
		if _, err := s.ActiveDefinition(ctx, feed.DefaultName, "alpha"); !errors.Is(err, ErrDefinitionNotFound) {
			t.Fatalf("empty feed: %v", err)
		}

		first := []feed.Definition{
			syntheticDefinition("alpha", "id: alpha\nname: Alpha\nlinks: [https://alpha.example/]\n"),
			syntheticDefinition("beta", "id: beta\nname: Beta\n"),
			syntheticDefinition("broken", "id: [\n"),
		}
		set1, err := s.StageDefinitionSet(ctx, row.ID, definitionPin(1), first)
		pcdCheck(t, err)
		if r := set1.Report; r.Valid != 2 || r.Invalid != 1 || r.Carried != 0 || !slices.Equal(r.Added, []string{"alpha", "beta"}) ||
			len(r.Failures) != 1 || r.Failures[0].ID != "broken" || r.Failures[0].Issues[0].Code != feed.CodeYAML {
			t.Fatalf("first report = %+v", r)
		}
		if set1.Status != definitionset.StatusStaged {
			t.Fatalf("status = %s", set1.Status)
		}
		// Staged sets are not visible to resolution.
		if _, err := s.ActiveDefinition(ctx, feed.DefaultName, "alpha"); !errors.Is(err, ErrDefinitionNotFound) {
			t.Fatalf("staged set resolved: %v", err)
		}
		restaged, err := s.StageDefinitionSet(ctx, row.ID, definitionPin(1), first)
		pcdCheck(t, err)
		if restaged.ID != set1.ID {
			t.Fatal("restaging the same commit created a new set")
		}
		_, err = s.ActivateDefinitionSet(ctx, row.ID, definitionPin(1).Commit)
		pcdCheck(t, err)
		alpha, err := s.ActiveDefinition(ctx, feed.DefaultName, "alpha")
		pcdCheck(t, err)
		if alpha.Meta.Name != "Alpha" || alpha.Commit != definitionPin(1).Commit || !strings.HasPrefix(string(alpha.Body), "id: alpha") {
			t.Fatalf("alpha = %+v", alpha)
		}
		if _, err := s.ActiveDefinition(ctx, feed.DefaultName, "broken"); !errors.Is(err, ErrDefinitionNotFound) {
			t.Fatalf("invalid file resolved: %v", err)
		}

		// alpha breaks, beta changes, gamma arrives: alpha keeps its valid body (ACQ-048).
		second := []feed.Definition{
			syntheticDefinition("alpha", "id: alpha\nsearch: {{ bad\n"),
			syntheticDefinition("beta", "id: beta\nname: Beta 2\n"),
			syntheticDefinition("gamma", "id: gamma\nname: Gamma\n"),
		}
		set2, err := s.StageDefinitionSet(ctx, row.ID, definitionPin(2), second)
		pcdCheck(t, err)
		if r := set2.Report; r.Carried != 1 || !slices.Equal(r.Changed, []string{"beta"}) || !slices.Equal(r.Added, []string{"gamma"}) || len(r.Removed) != 0 {
			t.Fatalf("second report = %+v", r)
		}
		_, err = s.ActivateDefinitionSet(ctx, row.ID, definitionPin(2).Commit)
		pcdCheck(t, err)
		carried, err := s.ActiveDefinition(ctx, feed.DefaultName, "alpha")
		pcdCheck(t, err)
		if carried.SHA256 != alpha.SHA256 || carried.Commit != definitionPin(2).Commit {
			t.Fatalf("carried alpha = %+v", carried)
		}
		beta, err := s.ActiveDefinition(ctx, feed.DefaultName, "beta")
		pcdCheck(t, err)
		if beta.Meta.Name != "Beta 2" {
			t.Fatalf("beta = %+v", beta)
		}

		// Revert to the previous set (ACQ-052).
		_, err = s.ActivateDefinitionSet(ctx, row.ID, definitionPin(1).Commit)
		pcdCheck(t, err)
		if beta, _ := s.ActiveDefinition(ctx, feed.DefaultName, "beta"); beta.Meta.Name != "Beta" {
			t.Fatalf("reverted beta = %+v", beta)
		}
		active, err := s.Catalog.DefinitionSet.Query().Where(definitionset.StatusEQ(definitionset.StatusActive)).Count(ctx)
		pcdCheck(t, err)
		if active != 1 {
			t.Fatalf("active sets = %d", active)
		}

		// Two more activations prune to three retained sets and drop orphaned bodies.
		for n := 3; n <= 4; n++ {
			_, err := s.StageDefinitionSet(ctx, row.ID, definitionPin(n), []feed.Definition{
				syntheticDefinition("delta", fmt.Sprintf("id: delta\nname: Delta %d\n", n)),
			})
			pcdCheck(t, err)
			_, err = s.ActivateDefinitionSet(ctx, row.ID, definitionPin(n).Commit)
			pcdCheck(t, err)
		}
		sets, err := s.Catalog.DefinitionSet.Query().All(ctx)
		pcdCheck(t, err)
		var commits []string
		for _, set := range sets {
			commits = append(commits, set.Commit)
		}
		slices.Sort(commits)
		if want := []string{definitionPin(1).Commit, definitionPin(3).Commit, definitionPin(4).Commit}; !slices.Equal(commits, want) {
			t.Fatalf("retained = %v", commits)
		}
		bodies, err := s.Catalog.DefinitionBody.Query().Count(ctx)
		pcdCheck(t, err)
		if bodies != 4 { // alpha, beta (set 1), delta 3, delta 4
			t.Fatalf("bodies = %d", bodies)
		}
		if _, err := s.ActivateDefinitionSet(ctx, row.ID, definitionPin(2).Commit); !errors.Is(err, ErrDefinitionSetGone) {
			t.Fatalf("pruned set activated: %v", err)
		}

		updatePin := func(version int, pin feed.Pin) (updated *ent.DefinitionFeed, err error) {
			err = s.Transact(ctx, func(tx *Tx) error {
				updated, err = tx.UpdateDefinitionFeedPin(ctx, feed.DefaultName, version, pin)
				return err
			})
			return updated, err
		}
		updated, err := updatePin(row.Version, definitionPin(9))
		pcdCheck(t, err)
		if updated.PinnedCommit != definitionPin(9).Commit || updated.Version != row.Version+1 {
			t.Fatalf("pin = %+v", updated)
		}
		if _, err := updatePin(row.Version, definitionPin(8)); !errors.Is(err, ErrDefinitionFeedPin) {
			t.Fatalf("stale pin update: %v", err)
		}
		if _, err := updatePin(updated.Version, feed.Pin{Commit: "main"}); !errors.Is(err, feed.ErrPin) {
			t.Fatalf("short pin: %v", err)
		}
	})
}
