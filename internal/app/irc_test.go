package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc/ircfake"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerdiscoveredrelease"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircchannel"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircnetwork"
)

const ircTestPasskey = "SYNTHETICRSSKEY42"

func ircAnnounceLine(id, name string) string {
	return "New Torrent Announcement: <TV :: Episodes HD>  Name:'" + name + "' uploaded by 'Anonymous' freeleech -  https://www.torrentleech.org/torrent/" + id
}

func createIRCIndexer(t *testing.T, app *App) gen.Indexer {
	t.Helper()
	def, enabled := "torrentleech", true
	row, _, err := app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Announce fixture", Driver: "torznab",
		BaseUrl: "https://tracker.invalid", ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey),
		IrcDefinitionId: &def, EnableIrc: &enabled, IrcSettings: &map[string]string{"rsskey": ircTestPasskey}})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestIRCIndexerSettingsAndInject(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()

	defs, err := app.ListIrcDefinitions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range defs.Items {
		if d.Id == "torrentleech" {
			found = len(d.Channels) > 0 && d.CardigannId != nil && *d.CardigannId == "torrentleech"
		}
	}
	if !found || defs.FeedCommit == nil || !strings.HasPrefix(*defs.FeedCommit, "embedded:") {
		t.Fatalf("IRC definitions %+v", defs)
	}

	enabled := true
	if _, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "No definition", Driver: "torznab", BaseUrl: "https://tracker.invalid",
		EnableIrc: &enabled}); err == nil {
		t.Fatal("enabling IRC without a definition was accepted")
	}
	missing := "no-such-definition"
	if _, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Missing definition", Driver: "torznab", BaseUrl: "https://tracker.invalid",
		IrcDefinitionId: &missing}); err == nil {
		t.Fatal("an unknown IRC definition was accepted")
	}

	row := createIRCIndexer(t, app)
	body, _ := json.Marshal(row)
	if strings.Contains(string(body), ircTestPasskey) || row.IrcSettingsSet == nil || len(*row.IrcSettingsSet) != 1 ||
		row.EnableIrc == nil || !*row.EnableIrc {
		t.Fatalf("indexer resource %s", body)
	}

	dry := true
	line := ircAnnounceLine("987654", "Invented Show S02E03 1080p WEB H264-GRP")
	result, err := app.InjectIndexerAnnounce(ctx, row.Id.String(), gen.IrcAnnounceInject{Lines: []string{line, "noise"}, DryRun: &dry})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Announces) != 1 || result.Incomplete != 1 || result.Announces[0].New ||
		result.Announces[0].Key != irc.TorrentKey("987654") || result.Announces[0].DownloadFactor == nil || *result.Announces[0].DownloadFactor != 0 {
		t.Fatalf("dry run %+v", result)
	}
	if n, _ := app.store.Catalog.IndexerDiscoveredRelease.Query().Count(ctx); n != 0 {
		t.Fatalf("dry run stored %d releases", n)
	}
	for i, want := range []bool{true, false} {
		result, err = app.InjectIndexerAnnounce(ctx, row.Id.String(), gen.IrcAnnounceInject{Lines: []string{line}})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Announces) != 1 || result.Announces[0].New != want {
			t.Fatalf("inject %d: %+v", i, result)
		}
	}
	saved, err := app.store.Catalog.IndexerDiscoveredRelease.Query().
		Where(indexerdiscoveredrelease.ReleaseKeyEQ(managed.ManagedResultID(row.Id.String(), irc.TorrentKey("987654")))).Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := json.Marshal(saved.Release)
	if saved.Release.Download != "" || strings.Contains(string(stored), ircTestPasskey) ||
		saved.Release.Attributes[irc.AttrOrigin] != irc.OriginIRC || managed.ManagedResultIndexer(saved.ReleaseKey) != row.Id.String() {
		t.Fatalf("stored release %s", stored)
	}
}

func TestIRCNetworkLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("connects to an in-process IRC server")
	}
	app := openIndexerTestApp(t)
	ctx := t.Context()
	srv, err := ircfake.Start(ircfake.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	host, port := srv.Addr()
	row := createIRCIndexer(t, app)
	def, _, err := managed.IRCDefinitionByID(ctx, app.store.Catalog, "torrentleech")
	if err != nil {
		t.Fatal(err)
	}
	channel := def.IRC.Channels[0]

	tls, bad := false, "bad nick!"
	if _, _, err := app.CreateIrcNetwork(ctx, gen.IrcNetworkCreate{Name: "Fake", Server: host, Port: &port, Tls: &tls, Nick: bad}); err == nil {
		t.Fatal("an invalid nick was accepted")
	}
	network, tag, err := app.CreateIrcNetwork(ctx, gen.IrcNetworkCreate{Name: "Fake", Server: host, Port: &port, Tls: &tls, Nick: "bonnybot",
		InviteCommand: nullable.NewNullableWithValue("Invitebot invite SECRETINVITE"),
		Channels:      &[]gen.IrcChannelInput{{Name: channel.Name, IndexerId: row.Id, Key: nullable.NewNullableWithValue("chankey")}}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(network)
	if strings.Contains(string(body), "SECRETINVITE") || strings.Contains(string(body), "chankey") || !network.InviteCommandSet ||
		len(network.Channels) != 1 || !network.Channels[0].KeySet {
		t.Fatalf("network resource %s", body)
	}
	// An update without channel keys keeps the stored key.
	name := "Fake network"
	network, tag, err = app.UpdateIrcNetwork(ctx, network.Id.String(), tag, gen.IrcNetworkUpdate{Name: &name,
		InviteCommand: nullable.NewNullNullable[string](),
		Channels:      &[]gen.IrcChannelInput{{Name: channel.Name, IndexerId: row.Id}}})
	if err != nil {
		t.Fatal(err)
	}
	if network.Name != name || network.InviteCommandSet || !network.Channels[0].KeySet {
		t.Fatalf("updated network %+v", network)
	}
	if _, _, err := app.UpdateIrcNetwork(ctx, network.Id.String(), `"1"`, gen.IrcNetworkUpdate{Name: &name}); err == nil {
		t.Fatal("a stale ETag was accepted")
	}

	app.managed.IRCSupervisorForTest().Reload = 200 * time.Millisecond
	// The default first reconnect delay, 15 s, is as long as waitForIRC waits.
	app.managed.IRCSupervisorForTest().Connect = func(ctx context.Context, cfg irc.Config, h irc.Handler) {
		cfg.Backoff.Min = 200 * time.Millisecond
		irc.Run(ctx, cfg, h)
	}
	app.managed.StartIRC(ctx)
	if !srv.WaitJoined(channel.Name, 15*time.Second) {
		t.Fatal("the network did not join the announce channel")
	}
	if !slices.Contains(srv.Received(), "JOIN "+channel.Name+" chankey") {
		t.Fatalf("the channel key was not sent: %q", srv.Received())
	}
	waitForIRC(t, func() bool {
		n, err := app.store.Catalog.IrcNetwork.Get(ctx, network.Id.String())
		return err == nil && n.State == string(irc.StateConnected) && n.HolderNode != ""
	})
	waitForIRC(t, func() bool {
		ix, err := managed.ReadIndexer(ctx, app.store.Catalog, row.Id.String())
		return err == nil && ix.Edges.State.Facets["irc"].State == "ok"
	})
	srv.Say(channel.Name, channel.Announcers[0], ircAnnounceLine("555001", "Another Invented Show S01E01 720p WEB H264-GRP"))
	waitForIRC(t, func() bool {
		n, _ := app.store.Catalog.IndexerDiscoveredRelease.Query().
			Where(indexerdiscoveredrelease.ReleaseKeyEQ(managed.ManagedResultID(row.Id.String(), irc.TorrentKey("555001")))).Count(ctx)
		return n == 1
	})
	got, _, err := app.GetIrcNetwork(ctx, network.Id.String())
	if err != nil || got.Status.State != "connected" || got.Channels[0].State != "joined" {
		t.Fatalf("network status %+v %v", got, err)
	}
	// Losing the connection sends irc.disconnected once, without server
	// text (PLT-074); the client reconnects.
	srv.DropAll()
	waitForIRC(t, func() bool {
		n, _ := app.store.Catalog.Event.Query().Where(event.TopicEQ("notifications"), event.TypeEQ(contract.IRCDisconnected)).Count(ctx)
		return n >= 1
	})
	notice := app.store.Catalog.Event.Query().Where(event.TopicEQ("notifications"), event.TypeEQ(contract.IRCDisconnected)).FirstX(ctx)
	var source contract.Source
	eventData(t, notice, &source)
	var data gen.NotificationIRCData
	if err := json.Unmarshal(source.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.NetworkId != network.Id.String() || data.NetworkName != name || data.State != string(irc.StateDisconnected) ||
		source.Subject.Kind != "irc_network" || source.Actor.Type != "system" {
		t.Fatalf("irc.disconnected = %+v %s", source, source.Data)
	}
	waitForIRC(t, func() bool {
		n, err := app.store.Catalog.IrcNetwork.Get(ctx, network.Id.String())
		return err == nil && n.State == string(irc.StateConnected)
	})
	app.managed.StopIRC()
	n, err := app.store.Catalog.IrcNetwork.Get(ctx, network.Id.String())
	if err != nil || n.State != string(irc.StateStopped) || n.HolderNode != "" {
		t.Fatalf("network after stop %+v %v", n, err)
	}
	ix, _ := managed.ReadIndexer(ctx, app.store.Catalog, row.Id.String())
	if _, ok := ix.Edges.State.Facets["irc"]; ok {
		t.Fatalf("irc facet after stop %+v", ix.Edges.State.Facets)
	}

	// Deleting the indexer removes its channels (ACQ-162).
	_, indexerTag, err := app.GetIndexer(ctx, row.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.DeleteIndexer(ctx, row.Id.String(), indexerTag); err != nil {
		t.Fatal(err)
	}
	if count, _ := app.store.Catalog.IrcChannel.Query().Where(ircchannel.NetworkIDEQ(network.Id.String())).Count(ctx); count != 0 {
		t.Fatalf("%d channels left after deleting the indexer", count)
	}
	if err := app.DeleteIrcNetwork(ctx, network.Id.String(), tag); err != nil {
		t.Fatal(err)
	}
	if exists, _ := app.store.Catalog.IrcNetwork.Query().Where(ircnetwork.IDEQ(network.Id.String())).Exist(ctx); exists {
		t.Fatal("network not deleted")
	}
}

func waitForIRC(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRSSReleaseKeyUsesTrackerTorrentID(t *testing.T) {
	rss := acquisition.Release{GUID: "https://www.torrentleech.org/torrent/987654", Key: strings.Repeat("a", 64)}
	if got := managed.RSSReleaseKey(&ent.Indexer{IrcDefinitionID: "torrentleech"}, rss); got != irc.TorrentKey("987654") {
		t.Fatalf("IRC-linked key %q", got)
	}
	if got := managed.RSSReleaseKey(&ent.Indexer{DefinitionID: "torrentleech"}, rss); got != irc.TorrentKey("987654") {
		t.Fatalf("Cardigann-linked key %q", got)
	}
	if got := managed.RSSReleaseKey(&ent.Indexer{}, rss); got != rss.Key {
		t.Fatalf("unlinked key %q", got)
	}
	rss.GUID = "urn:other:1"
	if got := managed.RSSReleaseKey(&ent.Indexer{IrcDefinitionID: "torrentleech"}, rss); got != rss.Key {
		t.Fatalf("unmatched key %q", got)
	}
}
