package irc

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/lease"
)

// LeasePool is the lease name prefix of IRC networks; leases are balanced
// across nodes with the platform spread rule (ACQ-138, PLT-060).
const LeasePool = "irc:"

// LeaseName is the platform lease of one network (ACQ-138).
func LeaseName(networkID string) string { return LeasePool + networkID }

// Binding connects one channel of a network to an indexer and its
// definition (ACQ-137).
type Binding struct {
	Channel    string
	IndexerID  string
	Priority   int
	Definition *Definition
	// DefChannel is the definition's parse block for the channel.
	DefChannel *Channel
	// Announcers overrides the definition's announcers when set.
	Announcers []string
	Settings   map[string]string // indexer setting values used by templates
	Secrets    []string          // secret setting values, kept out of attributes
	BaseURL    string            // indexer base URL; defaults to the definition's
}

// Network is the desired state of one network connection.
type Network struct {
	ID       string
	Name     string
	Config   Config
	Bindings []Binding
	// Revision changes whenever the connection must restart.
	Revision string
}

// Announced is one announce ready for evaluation.
type Announced struct {
	Network   string
	IndexerID string
	Announce  Announce
	Release   acquisition.Release
}

// Sink receives announces on the lease holder, in process (ACQ-140). The
// lease travels with the call so every derived write is fenced (ACQ-142);
// a zero lease means an injected announce (ACQ-145).
type Sink interface {
	Announce(ctx context.Context, held lease.Lease, item Announced) error
}

// Leaser is the subset of lease.Manager the supervisor uses.
type Leaser interface {
	Hold(ctx context.Context, name string, follow time.Duration, work func(context.Context, lease.Lease))
}

// Supervisor keeps one connection per enabled network on the node that
// holds its lease.
type Supervisor struct {
	Leases Leaser
	// Load returns the enabled networks with their bindings.
	Load func(ctx context.Context) ([]Network, error)
	Sink Sink
	// Status reports connection changes while this node holds the lease,
	// and a final StateStopped when it lets the lease go.
	Status func(ctx context.Context, network Network, held lease.Lease, status Status)
	// Run is the connection loop; tests may replace it. Defaults to Run.
	Connect func(ctx context.Context, cfg Config, h Handler)
	Reload  time.Duration // default 30s
	Follow  time.Duration // lease follow interval; default lease.DefaultFollow
	Log     *slog.Logger

	wake chan struct{}
	once sync.Once
}

// Wake makes the supervisor reload networks now.
func (s *Supervisor) Wake() {
	s.init()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Supervisor) init() { s.once.Do(func() { s.wake = make(chan struct{}, 1) }) }

type running struct {
	revision string
	cancel   context.CancelFunc
	done     chan struct{}
}

// Run supervises networks until ctx ends.
func (s *Supervisor) Run(ctx context.Context) {
	s.init()
	reload := s.Reload
	if reload <= 0 {
		reload = 30 * time.Second
	}
	active := map[string]*running{}
	defer func() {
		for _, r := range active {
			r.cancel()
			<-r.done
		}
	}()
	for {
		networks, err := s.Load(ctx)
		if err != nil && ctx.Err() == nil {
			s.log().Warn("irc: loading networks failed", "error", err)
		}
		if err == nil {
			wanted := map[string]bool{}
			for _, n := range networks {
				wanted[n.ID] = true
				if r, ok := active[n.ID]; ok && r.revision == n.Revision {
					continue
				}
				if r, ok := active[n.ID]; ok {
					r.cancel()
					<-r.done
				}
				active[n.ID] = s.start(ctx, n)
			}
			for id, r := range active {
				if !wanted[id] {
					r.cancel()
					<-r.done
					delete(active, id)
				}
			}
		}
		timer := time.NewTimer(reload)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (s *Supervisor) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Supervisor) start(parent context.Context, n Network) *running {
	ctx, cancel := context.WithCancel(parent)
	r := &running{revision: n.Revision, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		s.Leases.Hold(ctx, LeaseName(n.ID), s.Follow, func(ctx context.Context, held lease.Lease) {
			s.hold(ctx, n, held)
		})
	}()
	return r
}

// hold runs the connection while this node holds the network's lease.
func (s *Supervisor) hold(ctx context.Context, n Network, held lease.Lease) {
	connect := s.Connect
	if connect == nil {
		connect = Run
	}
	queue := make(chan Announced, 256)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for item := range queue {
			if err := s.Sink.Announce(ctx, held, item); err != nil {
				if errors.Is(err, lease.ErrLost) || ctx.Err() != nil {
					continue // the new holder's catch-up RSS covers it (ACQ-144)
				}
				s.log().Warn("irc: announce hand-off failed", "network", n.ID, "indexer", item.IndexerID, "error", err)
			}
		}
	}()
	pipeline := NewPipeline(n)
	status := func(st Status) {
		if s.Status != nil {
			s.Status(context.WithoutCancel(ctx), n, held, st)
		}
	}
	connect(ctx, n.Config, Handler{
		State: status,
		Message: func(line ChannelMessage) {
			for _, item := range pipeline.Line(line) {
				select {
				case queue <- item:
				default:
					s.log().Warn("irc: announce queue full; dropping announce", "network", n.ID)
				}
			}
		},
	})
	close(queue)
	wg.Wait()
	status(Status{State: StateStopped, Channels: map[string]ChannelState{}, Since: time.Now()})
}

// Pipeline turns channel lines into announces for one network: announcer
// filter, formatting removal, line assembly, variable mapping and Release
// conversion (ACQ-140).
type Pipeline struct {
	network    Network
	assemblers map[*Binding]*Assembler
	mu         sync.Mutex
}

// NewPipeline builds the pipeline of a network.
func NewPipeline(n Network) *Pipeline {
	p := &Pipeline{network: n, assemblers: map[*Binding]*Assembler{}}
	for i := range n.Bindings {
		b := &p.network.Bindings[i]
		p.assemblers[b] = NewAssembler(b.DefChannel)
	}
	return p
}

// Line processes one channel message and returns completed announces.
func (p *Pipeline) Line(line ChannelMessage) []Announced {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Announced
	for i := range p.network.Bindings {
		b := &p.network.Bindings[i]
		if !strings.EqualFold(b.Channel, line.Channel) || !announcer(b, line.Nick) {
			continue
		}
		vars, done := p.assemblers[b].Add(CleanMessage(line.Text))
		if !done {
			continue
		}
		item, err := Complete(p.network, b, vars, line.At)
		if err == nil {
			out = append(out, item)
		}
	}
	return out
}

// Complete builds the announce and Release for captured variables.
func Complete(n Network, b *Binding, vars map[string]string, at time.Time) (Announced, error) {
	a, err := b.Definition.Build(b.DefChannel, vars, b.Settings, b.BaseURL)
	if err != nil {
		return Announced{}, err
	}
	a.Channel, a.ReceivedAt = b.Channel, at.UTC()
	return Announced{Network: n.ID, IndexerID: b.IndexerID, Announce: a, Release: a.Release(b.Priority, n.Name, b.Secrets)}, nil
}

func announcer(b *Binding, nick string) bool {
	list := b.Announcers
	if len(list) == 0 {
		list = b.DefChannel.Announcers
	}
	if len(list) == 0 {
		return true
	}
	for _, a := range list {
		if strings.EqualFold(a, nick) {
			return true
		}
	}
	return false
}

// Inject runs raw announce lines through a binding as if they arrived on
// its channel (ACQ-145). Lines that complete no announce are reported by
// count only.
func Inject(n Network, b Binding, lines []string, at time.Time) ([]Announced, int) {
	assembler := NewAssembler(b.DefChannel)
	var out []Announced
	failed := 0
	pending := false
	for _, raw := range lines {
		vars, done := assembler.Add(CleanMessage(raw))
		if !done {
			pending = true
			continue
		}
		pending = false
		item, err := Complete(n, &b, vars, at)
		if err != nil {
			failed++
			continue
		}
		out = append(out, item)
	}
	if pending {
		failed++
	}
	return out, failed
}
