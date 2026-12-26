package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestNamingAdoptionSubtitleTags(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, true)
	dir := filepath.Join(config.AdoptionRoots[0], "Quiet Harbor")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Quiet.Harbor.2024.1080p.mkv", "Quiet.Harbor.2024.1080p.en.forced.sdh.srt", "poster.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("synthetic "+name), 0444); err != nil {
			t.Fatal(err)
		}
	}
	send := namingRequest(t, core, config)
	scan := namingBody[gen.LibraryAdoptionScan](t, send("POST", "library/adoption/scan", nil, "", 200))
	if len(scan.Candidates) != 1 {
		t.Fatalf("adoption candidates = %d", len(scan.Candidates))
	}
	checkExtras := func(extras []gen.LibraryExtra) {
		t.Helper()
		for _, extra := range extras {
			if strings.HasSuffix(extra.Path, ".srt") {
				if extra.Kind != gen.Subtitle || extra.Language == nil || *extra.Language != "en" ||
					extra.Forced == nil || !*extra.Forced || extra.HearingImpaired == nil || !*extra.HearingImpaired {
					t.Fatalf("subtitle tags = %+v", extra)
				}
				return
			}
		}
		t.Fatal("subtitle extra is missing")
	}
	candidate := scan.Candidates[0]
	checkExtras(candidate.Extras)
	confirmed := send("POST", "library/adoption/confirm", gen.LibraryAdoptionConfirmation{
		CandidateId: candidate.Id, Title: "Quiet Harbor", Year: 2024, Slot: Slot,
	}, "", 200)
	checkItem := func(item gen.Item) {
		t.Helper()
		if len(item.Files) != 1 || item.Files[0].Extras == nil {
			t.Fatalf("adopted item has no extras: %+v", item)
		}
		checkExtras(*item.Files[0].Extras)
	}
	checkItem(namingBody[gen.Item](t, confirmed))
	list := namingBody[gen.Items](t, send("GET", "items", nil, "", 200))
	if len(list.Items) != 1 {
		t.Fatalf("items after adoption = %d", len(list.Items))
	}
	checkItem(list.Items[0])

	rows, err := core.store.Catalog.CatalogFileExtra.Query().All(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatalf("persisted extras: %d, %v", len(rows), err)
	}
	for _, extra := range rows {
		if strings.HasSuffix(extra.Path, ".srt") && (extra.Language != "en" || !extra.Forced || !extra.HearingImpaired) {
			t.Fatalf("persisted subtitle tags = %+v", extra)
		}
	}
}
