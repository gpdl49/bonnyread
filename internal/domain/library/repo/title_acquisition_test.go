package repo

import (
	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"testing"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestRemovePopulatedTitle(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		for _, kind := range []string{"movie", "tv"} {
			t.Run(kind, func(t *testing.T) {
				ctx := t.Context()
				now := time.Now().UTC()
				f := newListFixture(t, config)
				workers := river.NewWorkers()
				river.AddWorker(workers, titleRemovalFixtureWorker{})
				if err := f.store.ConfigureQueue(workers); err != nil {
					t.Fatal(err)
				}
				c := f.store.Catalog
				createTitle := func() *ent.Title {
					create := c.Title.Create().SetMediaKind(title.MediaKind(kind))
					if kind == "tv" {
						return create.SetKind(title.KindSeries).SetEntityID(f.series.ID).SetSeriesType("standard").SaveX(ctx)
					}
					return create.SetKind(title.KindMovie).SetItemID(f.movie.ID).SaveX(ctx)
				}
				var aliasTitle *ent.Title
				if kind == "movie" {
					aliasTitle = c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).
						SetItemID(f.movie2.ID).SetCreatedAt(now.Add(-time.Hour)).SaveX(ctx)
				}
				owner := createTitle()
				if aliasTitle != nil {
					f.tx(t, func(tx *store.Tx) error {
						if err := metadatarepo.FoldTitles(ctx, tx, "movie", f.movie2.ID, f.movie.ID); err != nil {
							return err
						}
						return metadatarepo.FoldItem(ctx, tx, f.movie2.ID, f.movie.ID, now)
					})
					owner = c.Title.GetX(ctx, aliasTitle.ID)
				}
				row, root, slot := f.movie, f.root, f.movieSlot
				if kind == "tv" {
					row, root, slot = f.episode, "list-tv", f.tvSlot
					c.Follow.Create().SetEntityID(f.series.ID).SetSlotDefinitionID(slot).SetAdmission("all").SetMonitor("all").SetSearchOnAdd(true).ExecX(ctx)
					c.Follow.Create().SetEntityID(f.season.ID).SetSlotDefinitionID(slot).SetAdmission("all").SetMonitor("all").SetSearchOnAdd(true).ExecX(ctx)
				}
				provider, namespace := "tmdb", "movie"
				if kind == "tv" {
					provider, namespace = "tvdb", "episode"
				}
				tombstone := c.ExternalID.Create().SetItemID(row.ID).SetProvider(provider).SetNamespace(namespace).
					SetValue("999").SetState("deleted").SetConfirmedAt(now).SaveX(ctx)
				f.tx(t, func(tx *store.Tx) error {
					for _, code := range []string{metadatarepo.RemovedUpstream, metadatarepo.MergeBlocked} {
						if err := metadatarepo.IdentityIssue(ctx, tx, code, metadatarepo.IdentitySubject(tombstone), map[string]string{"fixture": "identity"}, now); err != nil {
							return err
						}
					}
					return nil
				})
				c.SlotDefinition.Create().SetID("second").SetName("Second").SetMediaKind(slotdefinition.MediaKind(kind)).
					SetQualityFamily("video").SetScoreDomain(kind).SetDiscriminator("second").ExecX(ctx)
				addPlacement := func(owner *ent.Title, id string) *ent.ItemSlot {
					t.Helper()
					p := c.TitleSlot.Create().SetTitleID(owner.ID).SetRootFolderID(root).SetSlotDefinitionID(id).
						SetQualityProfileID(f.profile).SetPath("fictional/" + id).SaveX(ctx)
					return c.ItemSlot.Create().SetTitleSlotID(p.ID).SetSlotDefinitionID(id).SetItemID(row.ID).SetMonitored(true).SaveX(ctx)
				}
				first, second := addPlacement(owner, slot), addPlacement(owner, "second")
				req := c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("alice").SetSlotDefinitionID(slot).
					SetItemID(row.ID).SetTargetKey(model.ItemTargetKey(row.ID)).SetQuotaUnits(1).SetStatus(intent.StatusPending).
					SetAvailabilityNotified(true).SaveX(ctx)
				f.tx(t, func(tx *store.Tx) error {
					_, err := catalogrow.EnsureTitleIntent(ctx, tx.Catalog, owner, model.OriginManual, slot, "")
					return err
				})
				for _, s := range []*ent.ItemSlot{first, second} {
					file := c.CatalogFile.Create().SetTitleSlotID(s.TitleSlotID).SetRootFolderID(root).
						SetPath(fmt.Sprintf("%s/video.mkv", s.SlotDefinitionID)).SetSizeBytes(10).SaveX(ctx)
					c.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(s.ID).ExecX(ctx)
					c.PendingGrab.Create().SetItemID(row.ID).SetSlot(s.SlotDefinitionID).SetReleaseKey("hold").SetIndexerID("fixture").
						SetTitle("Release").SetRelease(model.IndexerRelease{}).SetSource("rss").SetReason("delay").
						SetFirstSeenAt(now).SetWindowStart(now).SetDueAt(now).ExecX(ctx)
					c.SearchIntent.Create().SetItemID(row.ID).SetSlotDefinitionID(s.SlotDefinitionID).
						SetLane("backlog").SetReason("test").SetDedupeKey(s.SlotDefinitionID).ExecX(ctx)
					c.SearchLedger.Create().SetItemID(row.ID).SetSlotDefinitionID(s.SlotDefinitionID).
						SetLastSearchedAt(now).ExecX(ctx)
				}
				searchAction := "search"
				if kind == "tv" {
					searchAction = workflow.TVSearchAction
					c.TVSearch.Create().SetID("search").SetItemSlotID(first.ID).ExecX(ctx)
				} else {
					c.Search.Create().SetID("search").SetItemID(row.ID).ExecX(ctx)
				}
				c.Download.Create().SetID("downloading").SetReleaseTitle("In flight").SetReleaseID("r1").SetNzbURL("fixture").SetPhase("downloading").ExecX(ctx)
				c.DownloadTarget.Create().SetDownloadID("downloading").SetItemID(row.ID).SetSlotDefinitionID(slot).SetItemSlotID(first.ID).ExecX(ctx)
				c.Download.Create().SetID("seeder").SetReleaseTitle("Seeded").SetReleaseID("r2").SetNzbURL("fixture").SetPhase("imported").
					SetRetention(download.RetentionSeeding).SetClientID("fixture-token").SetTorrentTarget("fixture").
					SetSeedObligation(&model.SeedObligation{Mode: model.SeedRatioOrTime, MinRatio: 2}).ExecX(ctx)
				c.DownloadTarget.Create().SetDownloadID("seeder").SetItemID(row.ID).SetSlotDefinitionID("second").SetItemSlotID(second.ID).ExecX(ctx)
				c.ImportOp.Create().SetID("finished").SetOwner("seeder").SetPlan([]byte("{}")).SetState("done").ExecX(ctx)
				if kind == "tv" {
					c.TVPackDownload.Create().SetDownloadID("seeder").SetTitleSlotID(second.TitleSlotID).SetRootFolderID(root).
						SetSeasonID(f.season.ID).SetPlacementPath("fictional/second").SetReleaseID("r2").SetFullSeason(true).ExecX(ctx)
				}

				job, err := f.store.Queue.Insert(ctx, workflow.Args{Action: searchAction, Target: "search"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				jobs := []int64{job.Job.ID}
				if kind == "movie" {
					reindex, err := f.store.Queue.Insert(ctx, workflow.Args{Action: "reindex", ItemID: row.ID}, nil)
					if err != nil {
						t.Fatal(err)
					}
					jobs = append(jobs, reindex.Job.ID)
				}
				f.tx(t, func(tx *store.Tx) error {
					return RemoveTitle(ctx, tx, owner.ID, RemoveTitleOptions{KeepFiles: true, Actor: "alice", Now: now,
						CancelJobs: func(ctx context.Context, tx *store.Tx, searches []string, movieID *int64, placements []int64) error {
							return workflow.CancelTitleJobs(ctx, f.store, tx, searches, movieID, placements)
						}})
				})
				for _, id := range jobs {
					cancelled, err := f.store.Queue.JobGet(ctx, id)
					if err != nil || cancelled.State != rivertype.JobStateCancelled {
						t.Fatalf("job survived removal: %+v, %v", cancelled, err)
					}
				}
				if c.Title.Query().ExistX(ctx) || c.TitleSlot.Query().ExistX(ctx) || c.ItemSlot.Query().ExistX(ctx) || c.Follow.Query().ExistX(ctx) ||
					c.Intent.Query().Where(intent.OriginNEQ(intent.OriginUserRequest)).ExistX(ctx) ||
					c.CatalogFileLink.Query().ExistX(ctx) || c.CatalogFile.Query().Where(catalogfile.TitleSlotIDNotNil()).ExistX(ctx) ||
					c.PendingGrab.Query().ExistX(ctx) || c.Search.Query().ExistX(ctx) || c.TVSearch.Query().ExistX(ctx) ||
					c.SearchIntent.Query().ExistX(ctx) || c.SearchLedger.Query().ExistX(ctx) ||
					c.DownloadTarget.Query().ExistX(ctx) || c.TVPackDownload.Query().ExistX(ctx) || c.ImportOp.Query().ExistX(ctx) {
					t.Fatal("removed title left catalogue or acquisition state behind")
				}
				if c.CatalogFile.Query().CountX(ctx) != 2 {
					t.Fatal("kept files were lost")
				}
				if c.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).ExistX(ctx) ||
					c.ExternalID.GetX(ctx, tombstone.ID).State != "deleted" {
					t.Fatal("title removal must resolve library issues and preserve provider tombstones")
				}
				if kind == "movie" {
					alias, err := metadatarepo.FindIdentity(ctx, c, "tmdb", "movie", "2")
					if err != nil || alias == nil || alias.State != "merged" || *alias.ItemID != f.movie.ID {
						t.Fatalf("title removal broke the folded alias: %+v, %v", alias, err)
					}
				}
				withdrawn := c.Intent.GetX(ctx, req.ID)
				if withdrawn.Status != intent.StatusWithdrawn || withdrawn.WithdrawalReason == nil || withdrawn.AvailabilityNotified != nil {
					t.Fatalf("withdrawn request = %+v", withdrawn)
				}
				seed := c.Download.Query().OnlyX(ctx)
				if seed.ID != "seeder" || seed.Retention != download.RetentionSeeding || seed.ClientID != "fixture-token" ||
					seed.SeedObligation.MinRatio != 2 || seed.Removal != nil {
					t.Fatalf("detached seed obligation = %+v", seed)
				}
				newTitle := createTitle()
				newSlot := addPlacement(newTitle, slot)
				if newTitle.ID == owner.ID || newSlot.ID == first.ID || newSlot.SearchHold || newSlot.Coverage != "none" {
					t.Fatalf("re-added title did not start clean: %+v", newSlot)
				}
			})
		}
	})
}

type titleRemovalFixtureWorker struct {
	river.WorkerDefaults[workflow.Args]
}

func (titleRemovalFixtureWorker) Work(context.Context, *river.Job[workflow.Args]) error { return nil }
