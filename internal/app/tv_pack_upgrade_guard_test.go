package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
)

const upgradeSingle = "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test"

func TestTVUpgradeSearchRejectsPacksWithCoveredGain(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
			case "tvsearch":
				fmt.Fprintf(w, `<rss><channel>
				  <item><guid>pack</guid><title>Quiet.Harbor.S01.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=pack" length="4500000000"/><attr name="category" value="5000"/></item>
				  <item><guid>single</guid><title>%s</title><enclosure url="/api?t=get&amp;id=single" length="1500000000"/><attr name="category" value="5000"/></item>
				</channel></rss>`, upgradeSingle)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(upstream.Close)
		f := newTVGrabFixture(t, db, upstream.URL)
		seedPackIncumbent(t, f, "720p")
		f.app.managed.SetBudgetForTest(func(context.Context, string, string) (int, time.Time, error) { return -1, time.Time{}, nil })
		budgets, err := f.app.managed.SearchBudgets(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error {
			if _, err := f.app.managed.QueueItemSearch(f.ctx, tx, f.items[1], searchintent.LaneBacklog, "cutoff_unmet", nil); err != nil {
				return err
			}
			_, err := f.app.managed.DispatchSearchQueue(f.ctx, tx, budgets)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		searchID := f.app.store.Catalog.TVSearch.Query().OnlyIDX(f.ctx)
		if err := f.app.Start(f.ctx); err != nil {
			t.Fatal(err)
		}
		waitForTVSearch(t, f.app, searchID, tvsearch.StateSucceeded)
		verifyPackUpgradeSingle(t, f)
	})
}

func TestTVUpgradeRSSPackGain(t *testing.T) {
	for _, tc := range []struct {
		name, coordinates, incumbent string
		withSingle                   bool
		want                         int
	}{
		{"pack and single", "S01", "720p", true, 1},
		{"range and single", "S01E01-E02", "720p", true, 1},
		{"pack only", "S01", "720p", false, 0},
		{"range only", "S01E01-E02", "720p", false, 0},
		{"any with only missing gains", "S01", "1080p", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
				f, upstream := newTVRSSFixture(t, config, "newznab")
				seedPackIncumbent(t, f, tc.incumbent)
				c := f.app.store.Catalog
				if tc.incumbent == "1080p" {
					c.TitleSlot.Update().SetPackPolicyOverride(map[string]any{"policy": "any"}).ExecX(f.ctx)
					c.QualityProfile.UpdateOneID(c.TitleSlot.Query().OnlyX(f.ctx).QualityProfileID).SetCutoff("WEBDL-1080p").ExecX(f.ctx)
				}
				index := c.Indexer.GetX(f.ctx, f.indexerID)
				pack, link := tvRSSOffer(index, 1, "Quiet.Harbor."+tc.coordinates+".1080p.WEB-DL.H264-Test", 4_500_000_000, upstream)
				releases := []*ent.IndexerDiscoveredRelease{pack}
				links := map[string]string{"1": link}
				if tc.withSingle {
					single, link := tvRSSOffer(index, 2, upgradeSingle, 1_500_000_000, upstream)
					releases, links["2"] = append(releases, single), link
				}
				plan, err := f.app.tvSearch().PrepareFeed(f.ctx, releases, links)
				if err != nil || plan == nil {
					t.Fatalf("prepare feed: %v", err)
				}
				if err := f.app.store.Transact(f.ctx, func(tx *store.Tx) error { return plan.Commit(f.ctx, tx) }); err != nil {
					t.Fatal(err)
				}
				if got := c.DownloadTarget.Query().CountX(f.ctx); got != tc.want {
					t.Fatalf("targets = %d, want %d; decisions %v", got, tc.want, c.GrabDecision.Query().AllX(f.ctx))
				}
				if tc.withSingle {
					verifyPackUpgradeSingle(t, f)
				} else if tc.want > 0 {
					if c.TVPackDownload.Query().CountX(f.ctx) != 1 ||
						c.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(f.slots[1])).ExistX(f.ctx) {
						t.Fatal("any pack targeted its already covered episode")
					}
				} else {
					d := c.GrabDecision.Query().OnlyX(f.ctx)
					if d.Verdict != grabdecision.VerdictRejected || !slices.Contains(d.Codes, tvcatalog.TVPackCoveredGain) {
						t.Fatalf("pack decision = %v", d)
					}
				}
			})
		})
	}
}

func seedPackIncumbent(t *testing.T, f *tvGrabFixture, resolution string) {
	t.Helper()
	c := f.app.store.Catalog
	placement := c.TitleSlot.Query().OnlyX(f.ctx)
	rel := filepath.Join(placement.Path, "Quiet.Harbor.S01E01."+resolution+".WEB-DL.mkv")
	root := c.RootFolder.GetX(f.ctx, placement.RootFolderID)
	destination := filepath.Join(root.Path, rel)
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("synthetic incumbent episode")
	if err := os.WriteFile(destination, content, 0600); err != nil {
		t.Fatal(err)
	}
	file := c.CatalogFile.Create().SetTitleSlotID(placement.ID).SetRootFolderID(placement.RootFolderID).
		SetPath(filepath.ToSlash(rel)).SetSizeBytes(int64(len(content))).SaveX(f.ctx)
	c.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(f.slots[1]).ExecX(f.ctx)
	c.ItemSlot.UpdateOneID(f.slots[1]).SetCoverage(itemslot.CoverageComplete).ExecX(f.ctx)
}

func verifyPackUpgradeSingle(t *testing.T, f *tvGrabFixture) {
	t.Helper()
	c := f.app.store.Catalog
	d := c.Download.Query().OnlyX(f.ctx)
	if d.ReleaseTitle != upgradeSingle || c.TVPackDownload.Query().ExistX(f.ctx) {
		t.Fatalf("single was displaced: %v", d)
	}
	decision := c.GrabDecision.Query().Where(grabdecision.VerdictEQ(grabdecision.VerdictRejected)).OnlyX(f.ctx)
	if !slices.Contains(decision.Codes, tvcatalog.TVPackCoveredGain) {
		t.Fatalf("blocked pack decision = %v", decision)
	}
}
