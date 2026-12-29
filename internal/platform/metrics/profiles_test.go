package metrics

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func exposition(t *testing.T, p *Process) string {
	t.Helper()
	families, err := p.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := WriteText(&out, families, nil); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestProfilePullMetrics(t *testing.T) {
	p := NewProcess()
	p.ObserveProfilePull("syn", "applied", 2*time.Second)
	p.ObserveProfilePull("syn", "blocked", time.Second)
	body := exposition(t, p)
	for _, want := range []string{
		`bonnyread_profiles_pull_total{db="syn",status="applied"} 1`,
		`bonnyread_profiles_pull_total{db="syn",status="blocked"} 1`,
		"bonnyread_profiles_pull_duration_seconds_count 2",
		"bonnyread_profiles_pull_duration_seconds_sum 3",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition lacks %q", want)
		}
	}
}

// TestCustomFormatTimeoutMetric checks that a custom-format match counts
// under its own source and not also under dotnetregex (PRF-102).
func TestCustomFormatTimeoutMetric(t *testing.T) {
	p := NewProcess()
	pattern, err := dotnetregex.NewCache(1).Compile(`^(a+)+$`)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = pattern.MatchCustomFormat(dotnetregex.NewText(strings.Repeat("a", 5000) + "!"))
	if !errors.Is(err, dotnetregex.ErrTimeout) {
		t.Fatalf("timeout err = %v", err)
	}
	body := exposition(t, p)
	for _, want := range []string{
		`bonnyread_regex_timeouts_total{source="custom_format"} 1`,
		`bonnyread_regex_timeouts_total{source="dotnetregex"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition lacks %q", want)
		}
	}
}

func TestProfileSnapshotGauges(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.ConfigureQueue(river.NewWorkers()); err != nil {
		t.Fatal(err)
	}
	git := db.Catalog.PcdDatabase.Create().SetName("Synthetic").SetShortName("syn").SetKind(pcddatabase.KindGit).
		SetPinnedCommit("aaa").SetRemoteHead("bbb").SaveX(ctx)
	db.Catalog.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).SaveX(ctx)
	broken := []model.PcdProblem{{Code: "pattern_compile"}}
	entity := func(name string, origin pcdentity.Origin, present bool) int64 {
		return db.Catalog.PcdEntity.Create().SetDatabaseID(git.ID).SetKind(pcdentity.KindRegex).SetName(name).SetNameFold(name).
			SetOrigin(origin).SetUpstreamPresent(present).SetProblems(broken).SaveX(ctx).ID
	}
	entity("upstream", pcdentity.OriginUpstream, true)
	entity("tombstone", pcdentity.OriginUpstream, false)
	detached := entity("detached", pcdentity.OriginDetached, false)
	db.Catalog.PcdPatch.Create().SetEntityID(detached).SetLayer(pcdpatch.LayerLocal).SetOp(pcdpatch.OpSet).SetPath("pattern").
		SetState(pcdpatch.StatePending).ExecX(ctx)

	s, err := LoadSnapshot(ctx, db.Catalog, db.State.DB, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cluster := &Cluster{}
	families, err := cluster.render(s)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := WriteText(&out, families, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`bonnyread_profiles_conflicts_pending{db="syn"} 1`,
		`bonnyread_profiles_conflicts_pending{db="local"} 0`,
		`bonnyread_profiles_detached_entities{db="syn"} 1`,
		`bonnyread_profiles_update_available{db="syn"} 1`,
		`bonnyread_profiles_update_available{db="local"} 0`,
		"bonnyread_profiles_regex_compile_errors 2",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("snapshot lacks %q\n%s", want, out.String())
		}
	}
}
