package app

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// TestProfileDatabaseUpdatePreview: a notify check builds the preview of a
// new head without pulling, the API returns it, and its slot counts follow
// the covered files' cutoff against the old and new profile (PRF-094).
func TestProfileDatabaseUpdatePreview(t *testing.T) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	c1 := repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})

	h := openIdentityApp(t, nil)
	owner := h.login()
	ctx := t.Context()
	body := fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q,"branch":"v2","strategy":"ask","updatePolicy":"notify"}`, repo.URL())
	w := h.send("POST", "/api/v1/profile-databases", body, cookieCredential(owner))
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w)
	if _, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerLink, ""); err != nil {
		t.Fatal(err)
	}

	// One covered movie whose WEB-DL file is below the Bluray cutoff.
	c := h.core.store.Catalog
	profile := c.QualityProfile.Query().Where(qualityprofile.Name("syn/1080p"), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
	c.RootFolder.Create().SetID("preview-movies").SetPath(t.TempDir()).SetMediaKind(rootfolder.MediaKindMovie).SetMarker(uuid.New()).ExecX(ctx)
	c.SlotDefinition.Create().SetID("movie-preview").SetMediaKind("movie").SetName("Preview").SetQualityFamily("video").
		SetScoreDomain("movie").SetDiscriminator("preview").ExecX(ctx)
	it := c.Item.Create().SetKind(item.KindMovie).SetTitle("Synthetic Film").SetCleanTitle("syntheticfilm").SetSortKey(0).
		SetCatalogState(item.CatalogStateComplete).SaveX(ctx)
	owned := c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(it.ID).SaveX(ctx)
	ts := c.TitleSlot.Create().SetTitleID(owned.ID).SetSlotDefinitionID("movie-preview").SetRootFolderID("preview-movies").
		SetPath("Synthetic Film").SetQualityProfileID(profile.ID).SaveX(ctx)
	slot := c.ItemSlot.Create().SetItemID(it.ID).SetTitleSlotID(ts.ID).SetSlotDefinitionID("movie-preview").
		SetMonitored(true).SetCoverage(itemslot.CoverageComplete).SaveX(ctx)
	file := c.CatalogFile.Create().SetTitleSlotID(ts.ID).SetRootFolderID("preview-movies").SetPath("Synthetic.Film.2020.1080p.WEB-DL.H264-Test.mkv").
		SetSizeBytes(1000).SetQuality("WEBDL-1080p").SetState(catalogfile.StatePresent).SaveX(ctx)
	c.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot.ID).ExecX(ctx)

	// c2 makes WEB-DL 1080p the cutoff and adds a custom format.
	c2 := repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps, "ops/1.webdl.sql": `
UPDATE quality_profile_qualities SET upgrade_until = 0 WHERE quality_profile_name = '1080p';
INSERT INTO quality_profile_qualities (quality_profile_name, quality_name, position, enabled, upgrade_until) VALUES ('1080p', 'WEBDL-1080p', 1, 1, 1);
INSERT INTO custom_formats (name, include_in_rename) VALUES ('Synthetic New', 0);
`})
	formats := c.CustomFormat.Query().CountX(ctx)
	if err := h.core.profileService().CheckProfileDatabase(ctx, db.Id); err != nil {
		t.Fatal(err)
	}
	row := c.PcdDatabase.GetX(ctx, db.Id)
	if *row.PinnedCommit != c1 || row.UpdatePreview == nil || row.UpdatePreview.Commit != c2 {
		t.Fatalf("notify check = pin %s, preview %+v", *row.PinnedCommit, row.UpdatePreview)
	}

	w = h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d/update-preview", db.Id), "", cookieCredential(owner))
	h.expect(w, 200, "")
	preview := decode[gen.ProfileDatabaseUpdatePreview](t, w)
	raw, _ := json.Marshal(preview)
	if preview.Status != gen.ProfilePreviewReady || preview.Commit.MustGet() != c2 || preview.FromCommit.MustGet() != c1 || preview.Added != 1 || preview.Changed != 1 {
		t.Fatalf("preview = %s", raw)
	}
	if len(preview.Profiles) != 1 || preview.Profiles[0].ProfileId != profile.ID || preview.Profiles[0].Slots != 1 || preview.Profiles[0].BecomeMet != 1 {
		t.Fatalf("preview slots = %s", raw)
	}
	// Nothing was pulled.
	if n := c.CustomFormat.Query().CountX(ctx); n != formats {
		t.Fatalf("custom formats after preview = %d", n)
	}

	// Another commit is queued once, then deduplicated.
	other := "f" + c1[1:]
	for range 2 {
		w = h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d/update-preview?commit=%s", db.Id, other), "", cookieCredential(owner))
		h.expect(w, 200, "")
		if got := decode[gen.ProfileDatabaseUpdatePreview](t, w); got.Status != gen.ProfilePreviewQueued || got.Commit.MustGet() != other {
			t.Fatalf("queued = %+v", got)
		}
	}
	jobs, err := h.core.store.Queue.JobList(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	queued := 0
	for _, job := range jobs.Jobs {
		if job.Kind == "pcd_preview" {
			queued++
		}
	}
	if queued != 1 {
		t.Fatalf("queued previews = %d", queued)
	}
	h.expect(h.send("GET", "/api/v1/profile-databases/999/update-preview", "", cookieCredential(owner)), 404, "not_found")
}
