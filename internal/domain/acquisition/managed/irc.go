package managed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	stdmaps "maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/lease"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionfeed"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerdiscoveredrelease"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircchannel"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircnetwork"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// IRC ingest runtime (03-acquisition §14): one supervisor per worker node
// keeps a connection for every enabled network whose lease irc:<id> this
// node holds (ACQ-138).

const (
	ircLeaseTTL = lease.DefaultTTL
)

type ircService struct {
	leases     *lease.Manager
	supervisor *irc.Supervisor

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func (app *Service) ConfigureIRC(nodeID, holderNode string) {
	app.ircNodeID = holderNode
	if nodeID == "" {
		nodeID = "local"
	}
	service := &ircService{leases: &lease.Manager{
		DB: app.store.State.DB, Node: nodeID, TTL: ircLeaseTTL, Pool: irc.LeasePool,
	}}
	service.supervisor = &irc.Supervisor{
		Leases: service.leases, Load: app.loadIRCNetworks, Sink: ircSink{app}, Status: app.ircStatus,
	}
	app.irc = service
}

func (app *Service) StartIRC(ctx context.Context) {
	if app == nil || app.irc == nil {
		return
	}
	service := app.irc
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.cancel != nil {
		return
	}
	ctx, service.cancel = context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	service.done = done
	go func() {
		defer close(done)
		service.supervisor.Run(ctx)
		leave, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := service.leases.Leave(leave); err != nil {
			slog.Warn("Could not leave the IRC lease pool", "error", err)
		}
	}()
}

func (app *Service) StopIRC() {
	if app == nil {
		return
	}
	service := app.irc
	if service == nil {
		return
	}
	service.mu.Lock()
	cancel, done := service.cancel, service.done
	service.cancel, service.done = nil, nil
	service.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// wakeIRC reloads networks after a configuration change on this node.
// Other nodes pick the change up at their next reload.
func (app *Service) wakeIRC() {
	if app.irc != nil {
		app.irc.supervisor.Wake()
	}
}

// ircDefinition resolves and compiles an indexer's IRC definition.
func IRCDefinitionByID(ctx context.Context, catalog *ent.Client, defID string) (*irc.Definition, definitions.Resolved, error) {
	resolved, err := definitions.ResolveKind(ctx, catalog, definitionfeed.KindIrc, defID)
	if err != nil {
		return nil, resolved, err
	}
	def, err := irc.Load(resolved.Body)
	if err != nil {
		return nil, resolved, err
	}
	if def.Tombstoned() || def.IRC == nil {
		return nil, resolved, fmt.Errorf("irc definition %s has no IRC section", defID)
	}
	return def, resolved, nil
}

// ircBinding builds the binding of one channel to its indexer (ACQ-137).
// Announce templates read the indexer's Cardigann settings and its IRC
// settings, IRC settings winning (ACQ-005).
func ircBinding(row *ent.Indexer, ch *ent.IrcChannel, def *irc.Definition) (irc.Binding, bool) {
	defChannel, ok := def.Channel(ch.Name)
	if !ok {
		if len(def.IRC.Channels) == 0 {
			return irc.Binding{}, false
		}
		defChannel = &def.IRC.Channels[0]
	}
	values := map[string]string{}
	stdmaps.Copy(values, row.Settings)
	stdmaps.Copy(values, row.IrcSettings)
	if row.APIKey != "" {
		values["apikey"] = cmpOr(values["apikey"], row.APIKey)
	}
	var secrets []string
	for name, value := range values {
		if value != "" && (def.Secret(name) || len(value) >= 6) {
			secrets = append(secrets, value)
		}
		_ = name
	}
	slices.Sort(secrets)
	return irc.Binding{
		Channel: ch.Name, IndexerID: row.ID, Priority: row.Priority, Definition: def, DefChannel: defChannel,
		Announcers: ch.Announcers, Settings: values, Secrets: secrets, BaseURL: row.BaseURL,
	}, true
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// loadIRCNetworks returns the enabled networks with their usable bindings.
func (app *Service) loadIRCNetworks(ctx context.Context) ([]irc.Network, error) {
	catalog := app.store.Catalog
	rows, err := catalog.IrcNetwork.Query().Where(ircnetwork.EnabledEQ(true)).
		WithChannels(func(q *ent.IrcChannelQuery) {
			q.Where(ircchannel.EnabledEQ(true)).WithIndexer().Order(ent.Asc(ircchannel.FieldName), ent.Asc(ircchannel.FieldID))
		}).Order(ent.Asc(ircnetwork.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	defs := map[string]*irc.Definition{}
	shas := map[string]string{}
	var out []irc.Network
	for _, row := range rows {
		n, err := app.ircNetwork(ctx, catalog, row, defs, shas)
		if err != nil {
			slog.Warn("irc: network configuration unusable", "network", row.ID, "error", err)
			continue
		}
		if len(n.Bindings) > 0 {
			out = append(out, n)
		}
	}
	return out, nil
}

func (app *Service) ircNetwork(ctx context.Context, catalog *ent.Client, row *ent.IrcNetwork, defs map[string]*irc.Definition, shas map[string]string) (irc.Network, error) {
	revision := sha256.New()
	fmt.Fprintf(revision, "network:%s:%d\n", row.ID, row.Version)
	n := irc.Network{ID: row.ID, Name: row.Name}
	channels := map[string]string{}
	for _, ch := range row.Edges.Channels {
		ix := ch.Edges.Indexer
		if ix == nil || !ix.EnableIrc || ix.IrcDefinitionID == "" {
			continue
		}
		def, ok := defs[ix.IrcDefinitionID]
		if !ok {
			loaded, resolved, err := IRCDefinitionByID(ctx, catalog, ix.IrcDefinitionID)
			if err != nil {
				slog.Warn("irc: indexer definition unusable", "indexer", ix.ID, "definition", ix.IrcDefinitionID, "error", err)
			}
			def, defs[ix.IrcDefinitionID], shas[ix.IrcDefinitionID] = loaded, loaded, resolved.SHA256
		}
		if def == nil {
			continue
		}
		b, ok := ircBinding(ix, ch, def)
		if !ok {
			continue
		}
		fmt.Fprintf(revision, "channel:%d:%s:%s:%d:%s\n", ch.ID, ch.Name, ix.ID, ix.Version, shas[ix.IrcDefinitionID])
		n.Bindings = append(n.Bindings, b)
		channels[ch.Name] = cmpOr(channels[ch.Name], ch.Key)
	}
	proxy, proxyRev, err := settings.Proxy(ctx, catalog, settings.Trackers(), row.ProxyID)
	if err != nil {
		return n, err
	}
	fmt.Fprintf(revision, "proxy:%s\n", proxyRev)
	dial, err := httpx.Dialer(proxy, nil)
	if err != nil {
		return n, err
	}
	if row.BouncerAddr != "" {
		bouncer, next := row.BouncerAddr, dial
		dial = func(ctx context.Context, network, _ string) (net.Conn, error) { return next(ctx, network, bouncer) }
	}
	n.Config = irc.Config{
		Server: row.Server, Port: row.Port, TLS: row.TLS, TLSPin: row.TLSPin, Pass: row.Pass, Nick: row.Nick,
		Auth: ircAuth(row.AuthMechanism), Account: row.AuthAccount, Password: row.AuthPassword,
		InviteCommand: row.InviteCommand, Dial: dial,
	}
	for _, name := range slices.Sorted(stdmaps.Keys(channels)) {
		n.Config.Channels = append(n.Config.Channels, irc.ChannelConfig{Name: name, Key: channels[name]})
	}
	n.Revision = hex.EncodeToString(revision.Sum(nil))
	return n, nil
}

func ircAuth(m ircnetwork.AuthMechanism) irc.AuthMechanism {
	switch m {
	case ircnetwork.AuthMechanismSasl:
		return irc.AuthSASL
	case ircnetwork.AuthMechanismNickserv:
		return irc.AuthNickServ
	}
	return irc.AuthNone
}

// ircSink hands announces to evaluation on the lease holder (ACQ-140). The
// RssSeen insert (IndexerDiscoveredRelease, shared with RSS: ACQ-100) and
// the evaluation job are written in one transaction fenced by the network
// lease (ACQ-142).
type ircSink struct{ app *Service }

func (s ircSink) Announce(ctx context.Context, held lease.Lease, item irc.Announced) error {
	fresh, err := s.app.storeAnnounce(ctx, held, item)
	outcome := "seen"
	switch {
	case err != nil:
		outcome = "failed"
	case fresh:
		outcome = "new"
	}
	metrics.Default.ObserveIRCAnnounce(item.Network, outcome)
	return err
}

// storeAnnounce records an announce and queues its evaluation. It reports
// false when RSS or an earlier announce already saw the key (ACQ-141). A
// zero lease means an injected announce (ACQ-145).
func (app *Service) storeAnnounce(ctx context.Context, held lease.Lease, item irc.Announced) (bool, error) {
	fresh := false
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if held.Name != "" {
			if err := lease.Fence(ctx, tx.SQL, held, tx.IsPostgres()); err != nil {
				return err
			}
		}
		row, err := tx.Catalog.Indexer.Query().Where(indexer.IDEQ(item.IndexerID)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		release := item.Release
		release.Attributes = stdmaps.Clone(release.Attributes)
		key := ManagedResultID(row.ID, release.Key)
		seen, err := tx.Catalog.IndexerDiscoveredRelease.Query().Where(indexerdiscoveredrelease.IndexerIDEQ(row.ID),
			indexerdiscoveredrelease.ReleaseKeyEQ(key)).Exist(ctx)
		if err != nil || seen {
			return err
		}
		link := release.Download
		release.Download = ""
		saved, err := tx.Catalog.IndexerDiscoveredRelease.Create().SetIndexerID(row.ID).SetReleaseKey(key).SetRelease(release).Save(ctx)
		if err != nil {
			return err
		}
		fresh = true
		torrentEnabled, err := app.torrentConfigured(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		links := map[string]string{}
		if link != "" && (release.Protocol != model.ProtocolTorrent || torrentEnabled) {
			links[strconv.Itoa(saved.ID)] = link
		}
		_, err = app.store.Queue.InsertTx(ctx, tx.SQL, IndexerEvaluateArgs{IDs: []int{saved.ID}, Links: links},
			&river.InsertOpts{Priority: 1})
		return err
	})
	return fresh, err
}

// ircFacet maps the network and channel state onto an indexer's irc facet
// (ACQ-139). An empty state removes the facet.
func ircFacet(status irc.Status, channel string) string {
	switch status.State {
	case irc.StateStopped:
		return ""
	case irc.StateAuthFailed:
		return "auth_failed"
	case irc.StateDisconnected:
		return "disconnected"
	case irc.StateConnected:
		switch status.Channels[channel] {
		case irc.ChannelJoined:
			return "ok"
		case irc.ChannelWaitingInvite:
			return "waiting_invite"
		case irc.ChannelFailed, irc.ChannelParted:
			return "disconnected"
		}
	}
	return "connecting"
}

// ircStatus records a status change reported by the lease holder: network
// runtime fields, indexer irc facets, the RSS multiplier, events and the
// RSS catch-up (ACQ-095, ACQ-139). Writes are fenced by the lease.
func (app *Service) ircStatus(ctx context.Context, n irc.Network, held lease.Lease, status irc.Status) {
	metrics.Default.SetIRCNetworkUp(n.ID, status.State == irc.StateConnected, status.State != irc.StateStopped)
	catchUp := false
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := lease.Fence(ctx, tx.SQL, held, tx.IsPostgres()); err != nil {
			return err
		}
		row, err := tx.Catalog.IrcNetwork.Get(ctx, n.ID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		node := app.ircNodeID
		if status.State == irc.StateStopped {
			node = ""
		}
		channels := map[string]string{}
		for name, state := range status.Channels {
			channels[name] = string(state)
		}
		changed := row.State != string(status.State)
		lost := row.State == string(irc.StateConnected) &&
			(status.State == irc.StateDisconnected || status.State == irc.StateAuthFailed)
		newHolder := status.State != irc.StateStopped && row.HolderNode != node
		if err := row.Update().SetHolderNode(node).SetState(string(status.State)).SetStateError(status.Error).
			SetStateSinceMs(status.Since.UnixMilli()).SetChannelStates(channels).Exec(ctx); err != nil {
			return err
		}
		if changed {
			if err := tx.Publish(ctx, "health", "acquisition.irc_state", map[string]any{
				"type": "acquisition.irc_state", "network": n.ID, "state": string(status.State), "channels": channels,
			}); err != nil {
				return err
			}
		}
		if lost {
			// irc.disconnected (PLT-074) carries no server text: the state
			// error can quote the server.
			payload, err := json.Marshal(map[string]string{"networkId": n.ID, "networkName": row.Name, "state": string(status.State)})
			if err != nil {
				return err
			}
			if err := tx.Publish(ctx, "notifications", contract.IRCDisconnected, contract.Source{
				Actor: contract.Actor{Type: "system", ID: "irc"}, Subject: contract.Subject{Kind: "irc_network", ID: n.ID}, Data: payload,
			}); err != nil {
				return err
			}
		}
		leftOK := false
		for _, b := range n.Bindings {
			left, err := app.setIRCFacet(ctx, tx, b.IndexerID, ircFacet(status, b.Channel))
			if err != nil {
				return err
			}
			leftOK = leftOK || left
		}
		catchUp = leftOK || newHolder
		return nil
	})
	if err == nil && catchUp {
		// Catch up with RSS for every bound indexer (ACQ-095, ACQ-144).
		seen := map[string]bool{}
		for _, b := range n.Bindings {
			if seen[b.IndexerID] {
				continue
			}
			seen[b.IndexerID] = true
			if err := app.CatchUpIndexerRSS(ctx, b.IndexerID); err != nil && ctx.Err() == nil {
				slog.Warn("irc: queueing the RSS catch-up failed", "indexer", b.IndexerID, "error", err)
			}
		}
	}
	if err != nil && !errors.Is(err, lease.ErrLost) && ctx.Err() == nil {
		slog.Warn("irc: recording network status failed", "network", n.ID, "error", err)
	}
}

// setIRCFacet writes an indexer's irc facet and reports whether it left
// ok. Entering or leaving ok re-syncs the RSS schedule (ACQ-095).
func (app *Service) setIRCFacet(ctx context.Context, tx *store.Tx, indexerID, state string) (bool, error) {
	row, err := tx.Catalog.Indexer.Query().Where(indexer.IDEQ(indexerID)).WithState().Only(ctx)
	if ent.IsNotFound(err) || (err == nil && row.Edges.State == nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	facets := stdmaps.Clone(row.Edges.State.Facets)
	if facets == nil {
		facets = map[string]acquisition.FacetState{}
	}
	before := facets["irc"]
	if before.State == state {
		return false, nil
	}
	now := time.Now().UTC()
	after := acquisition.FacetState{State: state, LastSuccess: before.LastSuccess, FailingSince: before.FailingSince}
	switch {
	case state == "":
		delete(facets, "irc")
	case state == "ok":
		after.LastSuccess, after.FailingSince = now, time.Time{}
		facets["irc"] = after
	default:
		if after.FailingSince.IsZero() {
			after.FailingSince = now
		}
		facets["irc"] = after
	}
	if err := row.Edges.State.Update().SetFacets(facets).Exec(ctx); err != nil {
		return false, err
	}
	row.Edges.State.Facets = facets
	if (before.State == "ok") != (state == "ok") {
		if err := app.SyncIndexerSchedule(ctx, tx, row); err != nil {
			return false, err
		}
	}
	if err := tx.Publish(ctx, "health", "acquisition.indexer_health", map[string]any{
		"type": "acquisition.indexer_health", "indexer": indexerID, "facet": "irc", "from": before.State, "to": state,
	}); err != nil {
		return false, err
	}
	return before.State == "ok", nil
}

// ircHealthCheck reports enabled networks that are not connected
// (ACQ-110). Health issues are notifiable, which carries irc.disconnected
// (ACQ-139).
type ircHealthCheck struct{ app *Service }

func (ircHealthCheck) ID() string              { return "irc" }
func (ircHealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (ircHealthCheck) Interval() time.Duration { return time.Minute }
func (ircHealthCheck) Triggers() []string      { return []string{"acquisition.irc_state", "irc.changed"} }

// ircConnectGrace keeps a network that is still connecting out of health.
const ircConnectGrace = 5 * time.Minute

func (check ircHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := check.app.store.Catalog.IrcNetwork.Query().Where(ircnetwork.EnabledEQ(true)).
		WithChannels(func(q *ent.IrcChannelQuery) { q.Where(ircchannel.EnabledEQ(true)) }).All(ctx)
	if err != nil {
		return nil, err
	}
	var issues []health.Issue
	now := time.Now()
	for _, row := range rows {
		if len(row.Edges.Channels) == 0 || row.State == string(irc.StateConnected) {
			continue
		}
		since := time.UnixMilli(row.StateSinceMs)
		if row.State != string(irc.StateAuthFailed) && row.State != string(irc.StateDisconnected) &&
			(row.StateSinceMs == 0 || now.Sub(since) < ircConnectGrace) {
			continue
		}
		severity := health.SeverityWarning
		if row.State == string(irc.StateAuthFailed) || (row.StateSinceMs > 0 && now.Sub(since) >= 6*time.Hour) {
			severity = health.SeverityError
		}
		issues = append(issues, health.Issue{Code: "irc_network_disconnected", Severity: severity, Subject: row.ID,
			Args: map[string]any{"networkId": row.ID, "name": row.Name, "state": cmpOr(row.State, "not_connected"),
				"error": strings.TrimSpace(row.StateError)}})
	}
	return issues, nil
}

// rssReleaseKey is the release key RSS records: the tracker torrent id key
// when the indexer's tracker alias extracts one from the GUID or comments
// link, so RSS and IRC dedupe against each other (ACQ-057, ACQ-100,
// ACQ-140); else the driver's key.
func RSSReleaseKey(row *ent.Indexer, release acquisition.Release) string {
	alias, ok := irc.AliasForIRC(row.IrcDefinitionID)
	if !ok && row.DefinitionID != "" {
		alias, ok = irc.AliasForCardigann(row.DefinitionID)
	}
	if !ok {
		return release.Key
	}
	if id, found := alias.TorrentID(release.GUID, release.Attributes["comments"], release.Attributes[irc.AttrInfoURL]); found {
		return irc.TorrentKey(id)
	}
	return release.Key
}

func (app *Service) IRCHealth() health.Check { return ircHealthCheck{app: app} }

// IRCSupervisorForTest exposes the connection fixture before startup.
func (app *Service) IRCSupervisorForTest() *irc.Supervisor { return app.irc.supervisor }
