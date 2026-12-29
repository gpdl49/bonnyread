package client

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
)

func ptr[T any](v T) *T { return &v }

type fakeTransport struct {
	torrents []qbittorrent.Torrent
	added    qbittorrent.AddRequest
	addErr   error
	listed   [2]string
}

func (f *fakeTransport) Version(context.Context) (string, error)      { return "2.11", nil }
func (f *fakeTransport) EnsureCategory(context.Context, string) error { return nil }
func (f *fakeTransport) Add(_ context.Context, r qbittorrent.AddRequest) (string, error) {
	f.added = r
	return "abc", f.addErr
}
func (f *fakeTransport) List(_ context.Context, category, hash string) ([]qbittorrent.Torrent, error) {
	f.listed = [2]string{category, hash}
	return f.torrents, nil
}
func (f *fakeTransport) FreeSpace(context.Context) (qbittorrent.Space, error) {
	return qbittorrent.Space{DefaultSavePath: "/d", Available: ptr[int64](7)}, nil
}
func (f *fakeTransport) Remove(context.Context, string, bool) error { return nil }

func TestTorrentAdapterListsMarkersFromSavePath(t *testing.T) {
	transport := &fakeTransport{torrents: []qbittorrent.Torrent{
		{Hash: "h1", Category: "bonnyread", SavePath: "/dl/bonnyread/0190a6b2-7c1d-7e3f-8a9b-0c1d2e3f4a5b", ContentPath: "/dl/bonnyread/0190a6b2-7c1d-7e3f-8a9b-0c1d2e3f4a5b/x.mkv",
			State: "uploading", Progress: ptr(1.0), Remaining: ptr[int64](0), Seeds: 3, Ratio: 0.5, SeedingTime: 60},
		{Hash: "h2", Category: "bonnyread", SavePath: "/dl/other", State: "stalledDL"},
		{Hash: "h4", Category: "bonnyread", SavePath: "/dl/bonnyread/not-a-uuid", State: "queuedDL"},
		{Hash: "h3", Category: "bonnyread", SavePath: "/dl/bonnyread/0190a6b2-7c1d-7e3f-8a9b-0c1d2e3f4a5c/", State: "missingFiles"},
	}}
	a := TorrentAdapter{Transport: transport, Kind: QBittorrent, Root: "/dl", Category: "bonnyread"}
	snap, err := a.List(context.Background(), ListScope{Kind: ScopeOurs, Ref: "h1"})
	if err != nil || !snap.OK || !snap.Complete {
		t.Fatalf("List = %+v, %v", snap, err)
	}
	if transport.listed != [2]string{"bonnyread", "h1"} {
		t.Fatalf("listed %v", transport.listed)
	}
	got, ambiguous := snap.Match("h1", "0190a6b2-7c1d-7e3f-8a9b-0c1d2e3f4a5b")
	if ambiguous || got == nil || got.State != StateSeeding || !got.Done || got.OutputPath != "/dl/bonnyread/0190a6b2-7c1d-7e3f-8a9b-0c1d2e3f4a5b/x.mkv" ||
		got.SeedingTime.Seconds() != 60 {
		t.Fatalf("match = %+v", got)
	}
	if bad, _ := snap.Match("", "0190a6b2-7c1d-7e3f-8a9b-0c1d2e3f4a5c"); bad == nil || bad.State != StateFailed || ProblemCode(bad.Detail) != "missing_files" {
		t.Fatalf("missing files = %+v", bad)
	}
	unmanaged := snap.Unmanaged("bonnyread")
	if len(unmanaged) != 2 || unmanaged[0].Ref != "h2" || !unmanaged[0].Active() || unmanaged[1].Ref != "h4" {
		t.Fatalf("unmanaged = %+v", unmanaged)
	}
}

func TestTorrentAdapterAdd(t *testing.T) {
	transport := &fakeTransport{}
	a := TorrentAdapter{Transport: transport, Kind: Transmission, Root: "/dl", Category: "bonnyread"}
	ref, err := a.Add(context.Background(), AddRequest{Marker: "m1", Payload: payload.Magnet{URI: payload.NewSecret("magnet:?xt=urn:btih:abc")}})
	if err != nil || ref != "abc" || transport.added.SavePath != "/dl/bonnyread/m1" || transport.added.Category != "bonnyread" ||
		transport.added.URL != "magnet:?xt=urn:btih:abc" {
		t.Fatalf("Add = %q %v %+v", ref, err, transport.added)
	}
	if _, err := a.Add(context.Background(), AddRequest{Marker: "m1", Payload: payload.NZB{}}); !errors.Is(err, ErrRejected) {
		t.Fatalf("NZB to torrent client = %v", err)
	}
	transport.addErr = qbittorrent.ErrRejected
	if _, err := a.Add(context.Background(), AddRequest{Marker: "m1", Payload: payload.Magnet{URI: payload.NewSecret("magnet:?x")}}); !Definitive(err) {
		t.Fatalf("rejected add = %v", err)
	}
	transport.addErr = context.DeadlineExceeded
	if _, err := a.Add(context.Background(), AddRequest{Marker: "m1", Payload: payload.Magnet{URI: payload.NewSecret("magnet:?x")}}); Definitive(err) {
		t.Fatalf("timeout must be ambiguous: %v", err)
	}
}

func TestTorrentStateTable(t *testing.T) {
	done := func(state string) qbittorrent.Torrent {
		return qbittorrent.Torrent{State: state, Progress: ptr(1.0), Remaining: ptr[int64](0), ContentPath: "/x"}
	}
	cases := []struct {
		in     qbittorrent.Torrent
		state  State
		active bool
	}{
		{qbittorrent.Torrent{State: "downloading"}, StateDownloading, true},
		{qbittorrent.Torrent{State: "stalledDL"}, StateDownloading, true},
		{qbittorrent.Torrent{State: "metaDL"}, StateMetadata, true},
		{qbittorrent.Torrent{State: "queuedDL"}, StateQueued, false},
		{qbittorrent.Torrent{State: "pausedDL"}, StatePaused, false},
		{qbittorrent.Torrent{State: "checkingDL"}, StateChecking, false},
		{qbittorrent.Torrent{State: "error"}, StateFailed, false},
		{done("stalledUP"), StateSeeding, false},
		{done("queuedUP"), StateCompleted, false},
		{done("stoppedUP"), StateStopped, false},
		{qbittorrent.Torrent{State: "uploading"}, StateWarning, false},
		{qbittorrent.Torrent{State: "unknown"}, StateWarning, false},
	}
	for _, c := range cases {
		state, _ := TorrentState(c.in)
		if state != c.state || (Observation{State: state}).Active() != c.active {
			t.Errorf("%s: state %s active %v", c.in.State, state, (Observation{State: state}).Active())
		}
	}
}

func TestCollapsed(t *testing.T) {
	if !Collapsed(5, 0) || Collapsed(2, 0) || Collapsed(5, 1) {
		t.Fatal("collapse heuristic")
	}
}

func ids(cs []Candidate) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

func TestSelect(t *testing.T) {
	all := []Candidate{
		{ID: "a", Protocol: Torrent, Enabled: true, Priority: 1},
		{ID: "b", Protocol: Torrent, Enabled: true, Priority: 1},
		{ID: "c", Protocol: Torrent, Enabled: true, Priority: 2},
		{ID: "t", Protocol: Torrent, Enabled: true, Priority: 1, Tags: []string{"anime"}},
		{ID: "n", Protocol: Usenet, Enabled: true, Priority: 1},
		{ID: "off", Protocol: Torrent, Enabled: false, Priority: 0},
	}
	if got := ids(Select(all, Routing{Protocol: Torrent}, nil)); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("untagged order = %v", got)
	}
	if got := ids(Select(all, Routing{Protocol: Torrent, Tags: []string{"anime"}}, nil)); !reflect.DeepEqual(got, []string{"t"}) {
		t.Fatalf("tagged = %v", got)
	}
	if got := ids(Select(all, Routing{Protocol: Torrent}, Cursors{1: 1})); !reflect.DeepEqual(got, []string{"b", "a", "c"}) {
		t.Fatalf("rotated = %v", got)
	}
	if got := ids(Select(all, Routing{Protocol: Torrent, Override: "c"}, nil)); !reflect.DeepEqual(got, []string{"c"}) {
		t.Fatalf("override = %v", got)
	}
	if got := Select(all, Routing{Protocol: Torrent, Override: "n"}, nil); len(got) != 0 {
		t.Fatalf("override of another protocol = %v", ids(got))
	}
	next := Advance(all, Routing{Protocol: Torrent}, nil, "a")
	if next[1] != 1 {
		t.Fatalf("advance a = %v", next)
	}
	if next = Advance(all, Routing{Protocol: Torrent}, next, "b"); next[1] != 0 {
		t.Fatalf("advance b = %v", next)
	}
}

func TestPollInterval(t *testing.T) {
	b := DefaultPollBands
	cases := []struct {
		load PollLoad
		want time.Duration
	}{
		{PollLoad{}, time.Minute},
		{PollLoad{Active: 1, Seeding: 4}, 5 * time.Second},
		{PollLoad{Subscribed: true}, 5 * time.Second},
		{PollLoad{Seeding: 2}, 5 * time.Minute},
		{PollLoad{Seeding: 2, Other: 1}, time.Minute},
	}
	for _, c := range cases {
		if got := PollInterval(b, c.load); got != c.want {
			t.Errorf("%+v: %v, want %v", c.load, got, c.want)
		}
	}
}
