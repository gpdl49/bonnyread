package irc

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc/ircfake"
	"github.com/gpdl49/bonnyread/internal/platform/lease"
)

// soloLeaser grants every lease at once with an increasing token.
type soloLeaser struct {
	mu    sync.Mutex
	token int64
	names []string
}

func (l *soloLeaser) Hold(ctx context.Context, name string, _ time.Duration, work func(context.Context, lease.Lease)) {
	l.mu.Lock()
	l.token++
	held := lease.Lease{Name: name, Token: l.token}
	l.names = append(l.names, name)
	l.mu.Unlock()
	work(ctx, held)
	<-ctx.Done()
}

type sinkRecorder struct {
	mu    sync.Mutex
	items []Announced
	held  []lease.Lease
	ch    chan struct{}
}

func (s *sinkRecorder) Announce(_ context.Context, held lease.Lease, item Announced) error {
	s.mu.Lock()
	s.items = append(s.items, item)
	s.held = append(s.held, held)
	s.mu.Unlock()
	s.ch <- struct{}{}
	return nil
}

func TestSupervisorDeliversAnnouncesUnderLease(t *testing.T) {
	srv, err := ircfake.Start(ircfake.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	host, port := srv.Addr()
	def := mustLoad(t, "torrentleech")
	channel := &def.IRC.Channels[0]
	network := Network{ID: "net1", Name: "Fake", Revision: "1",
		Config: Config{Server: host, Port: port, Nick: "bot", Channels: []ChannelConfig{{Name: channel.Name}}, Backoff: fastBackoff()},
		Bindings: []Binding{{Channel: channel.Name, IndexerID: "idx1", Priority: 10, Definition: def, DefChannel: channel,
			Settings: map[string]string{"rsskey": "RSSKEY"}, Secrets: []string{"RSSKEY"}}},
	}
	leaser := &soloLeaser{}
	sink := &sinkRecorder{ch: make(chan struct{}, 4)}
	var statusMu sync.Mutex
	var statuses []Status
	sup := &Supervisor{Leases: leaser, Sink: sink, Reload: time.Hour,
		Load: func(context.Context) ([]Network, error) { return []Network{network}, nil },
		Status: func(_ context.Context, _ Network, held lease.Lease, st Status) {
			statusMu.Lock()
			statuses = append(statuses, st)
			statusMu.Unlock()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	if !srv.WaitJoined(channel.Name, 10*time.Second) {
		t.Fatal("supervisor did not join the announce channel")
	}
	line := "New Torrent Announcement: <TV :: Episodes HD>  Name:'Invented Show S02E03 1080p WEB H264-GRP' uploaded by 'Anonymous' freeleech -  https://www.torrentleech.org/torrent/987654"
	srv.Say(channel.Name, "SomeoneElse", line) // not an announcer
	srv.Say(channel.Name, channel.Announcers[0], line)
	select {
	case <-sink.ch:
	case <-time.After(10 * time.Second):
		t.Fatal("no announce reached the sink")
	}
	cancel()
	<-done
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.items) != 1 {
		t.Fatalf("sink got %d announces", len(sink.items))
	}
	item, held := sink.items[0], sink.held[0]
	if held.Name != "irc:net1" || held.Token != 1 || item.IndexerID != "idx1" || item.Network != "net1" {
		t.Fatalf("item %+v held %+v", item, held)
	}
	r := item.Release
	if r.Title != "Invented Show S02E03 1080p WEB H264-GRP" || r.Key != TorrentKey("987654") || r.Attributes[AttrDownloadFactor] != "0" ||
		r.Download != "https://www.torrentleech.org/rss/download/987654/RSSKEY/Invented+Show+S02E03+1080p+WEB+H264-GRP.torrent" {
		t.Fatalf("release %+v", r)
	}
	statusMu.Lock()
	defer statusMu.Unlock()
	if statuses[len(statuses)-1].State != StateStopped {
		t.Fatalf("last status %+v", statuses[len(statuses)-1])
	}
}
