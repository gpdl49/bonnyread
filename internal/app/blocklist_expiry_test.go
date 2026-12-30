package app

import (
	"strconv"
	"strings"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

const blockHash = "0123456789abcdef0123456789abcdef01234567"

// A torrent failure blocklists the info hash, the release size and the
// Download's targets; the hash matches the release from any indexer
// (DLD-090). Expiry is set per entry and per reason (DLD-091).
func TestBlocklistIdentityAndExpiry(t *testing.T) {
	h := openIdentityApp(t, nil)
	core := h.core
	ctx := t.Context()
	login, err := core.Login(ctx, "fixture-owner", identityPassword)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := core.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	ctx = httpapi.WithPrincipal(ctx, principal)
	movie := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2024})
	size := int64(4 << 30)
	row, err := core.store.Catalog.Download.Create().SetID("failed-torrent").SetReleaseID("managed:tracker-a:42").
		SetReleaseTitle("Lantern.Harbor.2024.1080p.WEB-DL-Group").SetNzbURL("magnet:?xt=urn:btih:" + strings.ToUpper(blockHash)).
		SetReleaseSizeBytes(size).SetClientID(strings.ToUpper(blockHash)).SetPrivate(false).SetPhase(download.PhaseFailed).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error { return targetMovieID(ctx, tx, row.ID, movie.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error { return downloads.BlocklistDownload(ctx, tx, row, "torrent_error", true) }); err != nil {
		t.Fatal(err)
	}
	entry, err := core.store.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(row.ID)).Only(ctx)
	if err != nil || entry.InfoHash != blockHash || entry.SizeBytes == nil || *entry.SizeBytes != size || entry.IndexerID != "tracker-a" ||
		entry.ReleaseKey != "42" || len(entry.Targets) != 1 || entry.Targets[0].ItemID != movie.ID || entry.Targets[0].SlotDefinitionID == "" ||
		entry.ItemID == nil || *entry.ItemID != movie.ID || entry.ExpiresAt != nil {
		t.Fatalf("blocklist entry = %+v %v", entry, err)
	}

	index, err := downloads.LoadBlocklist(ctx, core.store.Catalog, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// The same torrent from another indexer, under another title, matches
	// on its hash; a torrent with another hash does not.
	if _, ok := index.Lookup(evaluate.Release{ID: "managed:tracker-b:7", IndexerID: "tracker-b", Title: "Other", InfoHash: strings.ToUpper(blockHash)}); !ok {
		t.Fatal("info hash did not match across indexers")
	}
	if _, ok := index.Lookup(evaluate.Release{ID: "managed:tracker-b:8", IndexerID: "tracker-b", Title: "Other", InfoHash: strings.Repeat("f", 40)}); ok {
		t.Fatal("another hash matched")
	}
	// The (title, size) fallback now has the recorded size.
	if _, ok := index.Lookup(evaluate.Release{ID: "managed:tracker-c:9", IndexerID: "tracker-c", Title: row.ReleaseTitle, Size: size}); !ok {
		t.Fatal("title and size fallback did not match")
	}

	page, err := core.ListBlocklist(ctx, gen.ListBlocklistParams{})
	if err != nil || len(page.Items) != 1 || page.Items[0].InfoHash == nil || *page.Items[0].InfoHash != blockHash ||
		page.Items[0].Targets == nil || len(*page.Items[0].Targets) != 1 || (*page.Items[0].Targets)[0].ItemId != strconv.FormatInt(movie.ID, 10) {
		t.Fatalf("blocklist page = %+v %v", page, err)
	}

	// Per entry: set, then clear.
	at := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	updated, err := core.UpdateBlocklistEntry(ctx, entry.ID, gen.BlocklistEntryUpdate{ExpiresAt: nullable.NewNullableWithValue(at)})
	if err != nil || updated.ExpiresAt == nil || !updated.ExpiresAt.Equal(at) {
		t.Fatalf("set expiry = %+v %v", updated, err)
	}
	updated, err = core.UpdateBlocklistEntry(ctx, entry.ID, gen.BlocklistEntryUpdate{ExpiresAt: nullable.NewNullNullable[time.Time]()})
	if err != nil || updated.ExpiresAt != nil {
		t.Fatalf("clear expiry = %+v %v", updated, err)
	}
	if _, err := core.UpdateBlocklistEntry(ctx, entry.ID+1000, gen.BlocklistEntryUpdate{ExpiresAt: nullable.NewNullNullable[time.Time]()}); err == nil {
		t.Fatal("missing entry updated")
	}

	// Per reason: a rule re-dates existing entries and applies to new ones.
	day := int64(86400)
	rules, err := core.ReplaceBlocklistExpiryRules(ctx, gen.BlocklistExpiryRules{Rules: []gen.BlocklistExpiryRule{
		{Reason: "torrent_error", ExpireAfterSeconds: nullable.NewNullableWithValue(day)},
		{Reason: "no_progress", ExpireAfterSeconds: nullable.NewNullNullable[int64]()},
	}})
	if err != nil || len(rules.Rules) != 2 {
		t.Fatalf("rules = %+v %v", rules, err)
	}
	entry = core.store.Catalog.Blocklist.GetX(ctx, entry.ID)
	if entry.ExpiresAt == nil || !entry.ExpiresAt.Equal(entry.CreatedAt.Add(24*time.Hour)) {
		t.Fatalf("re-dated entry expires at %v (created %v)", entry.ExpiresAt, entry.CreatedAt)
	}
	// A public no_progress entry is permanent under the null rule, not 30 days.
	stalled, err := core.store.Catalog.Download.Create().SetID("stalled-torrent").SetReleaseID("managed:tracker-a:43").
		SetReleaseTitle("Lantern.Harbor.2024.720p.WEB-DL-Group").SetNzbURL("magnet:?xt=urn:btih:" + strings.Repeat("a", 40)).
		SetClientID(strings.Repeat("a", 40)).SetPrivate(false).SetPhase(download.PhaseFailed).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error { return downloads.BlocklistDownload(ctx, tx, stalled, "no_progress", true) }); err != nil {
		t.Fatal(err)
	}
	if got := core.store.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(stalled.ID)).OnlyX(ctx); got.ExpiresAt != nil || got.ItemID != nil {
		t.Fatalf("ruled no_progress entry = %+v", got)
	}
	if _, err := core.ReplaceBlocklistExpiryRules(ctx, gen.BlocklistExpiryRules{Rules: []gen.BlocklistExpiryRule{
		{Reason: "x", ExpireAfterSeconds: nullable.NewNullNullable[int64]()}, {Reason: "x", ExpireAfterSeconds: nullable.NewNullNullable[int64]()},
	}}); err == nil {
		t.Fatal("duplicate reasons accepted")
	}
	// Without a rule the DLD-091 default returns.
	if _, err := core.ReplaceBlocklistExpiryRules(ctx, gen.BlocklistExpiryRules{Rules: []gen.BlocklistExpiryRule{}}); err != nil {
		t.Fatal(err)
	}
	if got, err := core.GetBlocklistExpiryRules(ctx); err != nil || len(got.Rules) != 0 {
		t.Fatalf("cleared rules = %+v %v", got, err)
	}
}
