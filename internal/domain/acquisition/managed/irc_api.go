package managed

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/lease"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircchannel"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircnetwork"
)

// IRC network settings and announce injection (03-acquisition §14,
// 11-api-and-clients).

// ListIrcDefinitions returns the valid definitions of the autobrr feed's
// active set.
func (app *Service) ListIrcDefinitions(ctx context.Context) (IRCDefinitions, error) {
	out := IRCDefinitions{Items: []IRCDefinition{}}
	row, err := app.store.Catalog.DefinitionFeed.Query().Where().WithActiveSet().All(ctx)
	if err != nil {
		return out, err
	}
	var setID *int64
	for _, feed := range row {
		if feed.ID == definitions.AutobrrFeed && feed.Edges.ActiveSet != nil {
			id, commit := feed.Edges.ActiveSet.ID, feed.Edges.ActiveSet.Commit
			setID, out.FeedCommit = &id, &commit
		}
	}
	if setID == nil {
		return out, nil
	}
	defs, err := app.store.Catalog.Definition.Query().Where(definition.SetIDEQ(*setID), definition.ValidEQ(true)).
		Order(ent.Asc(definition.FieldDefID)).All(ctx)
	if err != nil {
		return out, err
	}
	for _, d := range defs {
		def, err := irc.Load([]byte(d.Body))
		if err != nil || def.IRC == nil {
			continue
		}
		alias, _ := irc.AliasForIRC(d.DefID)
		out.Items = append(out.Items, IRCDefinition{ID: d.DefID, Definition: def, CardigannID: alias.Cardigann, NativeID: alias.Native})
	}
	return out, nil
}

func readIrcNetwork(ctx context.Context, catalog *ent.Client, id string) (*ent.IrcNetwork, error) {
	row, err := catalog.IrcNetwork.Query().Where(ircnetwork.IDEQ(id)).
		WithChannels(func(q *ent.IrcChannelQuery) { q.Order(ent.Asc(ircchannel.FieldName), ent.Asc(ircchannel.FieldID)) }).Only(ctx)
	return row, notFound(err, "IRC network not found.")
}

func (app *Service) ListIrcNetworks(ctx context.Context) ([]*ent.IrcNetwork, error) {
	return app.store.Catalog.IrcNetwork.Query().
		WithChannels(func(q *ent.IrcChannelQuery) { q.Order(ent.Asc(ircchannel.FieldName), ent.Asc(ircchannel.FieldID)) }).
		Order(ent.Asc(ircnetwork.FieldName), ent.Asc(ircnetwork.FieldID)).All(ctx)
}

func (app *Service) GetIrcNetwork(ctx context.Context, id string) (*ent.IrcNetwork, error) {
	return readIrcNetwork(ctx, app.store.Catalog, id)
}

var (
	ircServerPattern  = regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]+$`)
	ircNickPattern    = regexp.MustCompile(`^[^\s,:!@#&][^\s,:!@]*$`)
	ircChannelPattern = regexp.MustCompile(`^[#&!+][^\s,\x07]+$`)
)

func validateIrcNetwork(row *ent.IrcNetwork) error {
	row.Name, row.Server, row.Nick = strings.TrimSpace(row.Name), strings.TrimSpace(row.Server), strings.TrimSpace(row.Nick)
	switch {
	case row.Name == "" || len(row.Name) > 120:
		return problem(400, "validation_failed", "Enter a network name.")
	case !ircServerPattern.MatchString(row.Server) || len(row.Server) > 253:
		return problem(400, "validation_failed", "Enter the IRC server host name.")
	case row.Port < 1 || row.Port > 65535:
		return problem(400, "validation_failed", "Enter a port between 1 and 65535.")
	case !ircNickPattern.MatchString(row.Nick) || len(row.Nick) > 30:
		return problem(400, "validation_failed", "Enter a valid nick.")
	case row.AuthMechanism != ircnetwork.AuthMechanismNone && (row.AuthPassword == ""):
		return problem(400, "validation_failed", "Enter the SASL or NickServ password.")
	case row.TLSPin != "" && !row.TLS:
		return problem(400, "validation_failed", "A certificate pin needs TLS.")
	case row.InviteCommand != "" && !strings.Contains(strings.TrimSpace(row.InviteCommand), " "):
		return problem(400, "validation_failed", "Enter the invite command as \"<bot> <message>\".")
	}
	for _, value := range []string{row.Pass, row.AuthPassword, row.InviteCommand, row.Name, row.Nick, row.AuthAccount, row.BouncerAddr} {
		if strings.ContainsAny(value, "\r\n\x00") {
			return problem(400, "validation_failed", "IRC settings cannot contain line breaks.")
		}
	}
	if row.BouncerAddr != "" {
		if host, port, ok := strings.Cut(row.BouncerAddr, ":"); !ok || host == "" || port == "" {
			return problem(400, "validation_failed", "Enter the bouncer as host:port.")
		}
	}
	return nil
}

type ircChannelRow struct {
	name, indexerID, key string
	keySet               bool // false keeps the stored key (update only)
	announcers           []string
	enabled              bool
}

func ircChannelRows(input []IRCChannelInput) ([]ircChannelRow, error) {
	seen := map[string]bool{}
	var out []ircChannelRow
	for _, ch := range input {
		name := strings.TrimSpace(ch.Name)
		if !ircChannelPattern.MatchString(name) || len(name) > 200 {
			return nil, problem(400, "validation_failed", "Enter channel names starting with #.")
		}
		row := ircChannelRow{name: name, indexerID: ch.IndexerID, enabled: valueOr(ch.Enabled, true)}
		k := strings.ToLower(name) + "\x00" + row.indexerID
		if seen[k] {
			return nil, problem(400, "validation_failed", "List each channel once per indexer.")
		}
		seen[k] = true
		if ch.Key != nil {
			row.keySet, row.key = true, *ch.Key
		}
		if strings.ContainsAny(row.key, " \r\n,") {
			return nil, problem(400, "validation_failed", "Channel keys cannot contain spaces or commas.")
		}
		if ch.Announcers != nil {
			for _, a := range *ch.Announcers {
				if a = strings.TrimSpace(a); a != "" {
					row.announcers = append(row.announcers, a)
				}
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// replaceIrcChannels writes a network's channel list. A channel keeps its
// stored key unless the input sent one.
func replaceIrcChannels(ctx context.Context, tx *store.Tx, networkID string, rows []ircChannelRow) error {
	existing, err := tx.Catalog.IrcChannel.Query().Where(ircchannel.NetworkIDEQ(networkID)).All(ctx)
	if err != nil {
		return err
	}
	keys := map[string]string{}
	for _, ch := range existing {
		keys[strings.ToLower(ch.Name)+"\x00"+ch.IndexerID] = ch.Key
	}
	if _, err := tx.Catalog.IrcChannel.Delete().Where(ircchannel.NetworkIDEQ(networkID)).Exec(ctx); err != nil {
		return err
	}
	for _, ch := range rows {
		exists, err := tx.Catalog.Indexer.Query().Where(indexer.IDEQ(ch.indexerID)).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return problem(422, "validation_failed", "Choose an existing indexer for each channel.")
		}
		key := ch.key
		if !ch.keySet {
			key = keys[strings.ToLower(ch.name)+"\x00"+ch.indexerID]
		}
		announcers := ch.announcers
		if announcers == nil {
			announcers = []string{}
		}
		if err := tx.Catalog.IrcChannel.Create().SetNetworkID(networkID).SetName(ch.name).SetIndexerID(ch.indexerID).
			SetKey(key).SetAnnouncers(announcers).SetEnabled(ch.enabled).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func publishIrcChange(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id, action string) error {
	if err := audit.Record(identity.AuditRecord{Action: "irc_network." + action, TargetType: "irc_network", TargetID: id, Outcome: auditevent.OutcomeOk}); err != nil {
		return err
	}
	return tx.Publish(ctx, "health", "irc.changed", map[string]string{"id": id, "action": action})
}

func saveIrcNetwork(ctx context.Context, tx *store.Tx, row *ent.IrcNetwork, create bool) error {
	if err := settings.CheckRefs(ctx, tx.Catalog, row.ProxyID, nil); err != nil {
		return err
	}
	if create {
		return tx.Catalog.IrcNetwork.Create().SetID(row.ID).SetName(row.Name).SetServer(row.Server).SetPort(row.Port).
			SetTLS(row.TLS).SetTLSPin(row.TLSPin).SetPass(row.Pass).SetNick(row.Nick).SetAuthMechanism(row.AuthMechanism).
			SetAuthAccount(row.AuthAccount).SetAuthPassword(row.AuthPassword).SetInviteCommand(row.InviteCommand).
			SetBouncerAddr(row.BouncerAddr).SetBotMode(row.BotMode).SetEnabled(row.Enabled).SetNillableProxyID(row.ProxyID).Exec(ctx)
	}
	update := row.Update().SetName(row.Name).SetServer(row.Server).SetPort(row.Port).
		SetTLS(row.TLS).SetTLSPin(row.TLSPin).SetPass(row.Pass).SetNick(row.Nick).SetAuthMechanism(row.AuthMechanism).
		SetAuthAccount(row.AuthAccount).SetAuthPassword(row.AuthPassword).SetInviteCommand(row.InviteCommand).
		SetBouncerAddr(row.BouncerAddr).SetBotMode(row.BotMode).SetEnabled(row.Enabled).AddVersion(1)
	if row.ProxyID == nil {
		update.ClearProxyID()
	} else {
		update.SetProxyID(*row.ProxyID)
	}
	return update.Exec(ctx)
}

func (app *Service) CreateIrcNetwork(ctx context.Context, input IRCNetworkInput) (*ent.IrcNetwork, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	row := &ent.IrcNetwork{
		ID: id.String(), Name: valueOr(input.Name, ""), Server: valueOr(input.Server, ""), Port: valueOr(input.Port, 6697), TLS: valueOr(input.TLS, true),
		TLSPin: valueOr(input.TLSPin, ""), Nick: valueOr(input.Nick, ""),
		AuthMechanism: valueOr(input.AuthMechanism, ircnetwork.AuthMechanismNone),
		AuthAccount:   valueOr(input.AuthAccount, ""), BouncerAddr: valueOr(input.BouncerAddr, ""),
		BotMode: valueOr(input.BotMode, false), Enabled: valueOr(input.Enabled, true),
	}
	row.Pass = valueOr(input.Pass, row.Pass)
	row.AuthPassword = valueOr(input.AuthPassword, row.AuthPassword)
	row.InviteCommand = valueOr(input.InviteCommand, row.InviteCommand)
	row.ProxyID = valueOr(input.ProxyID, row.ProxyID)
	if err := validateIrcNetwork(row); err != nil {
		return nil, err
	}
	channels, err := ircChannelRows(valueOr(input.Channels, nil))
	if err != nil {
		return nil, err
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := saveIrcNetwork(ctx, tx, row, true); err != nil {
			return err
		}
		if err := replaceIrcChannels(ctx, tx, row.ID, channels); err != nil {
			return err
		}
		return publishIrcChange(ctx, tx, audit, row.ID, "created")
	})
	if err != nil {
		return nil, err
	}
	app.wakeIRC()
	return app.GetIrcNetwork(ctx, row.ID)
}

func (app *Service) UpdateIrcNetwork(ctx context.Context, id, tag string, input IRCNetworkInput) (*ent.IrcNetwork, error) {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := readIrcNetwork(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkIrcTag(row, tag); err != nil {
			return err
		}
		row.Name, row.Server, row.Port = valueOr(input.Name, row.Name), valueOr(input.Server, row.Server), valueOr(input.Port, row.Port)
		row.TLS, row.TLSPin, row.Nick = valueOr(input.TLS, row.TLS), valueOr(input.TLSPin, row.TLSPin), valueOr(input.Nick, row.Nick)
		row.AuthMechanism = valueOr(input.AuthMechanism, row.AuthMechanism)
		row.AuthAccount, row.BouncerAddr = valueOr(input.AuthAccount, row.AuthAccount), valueOr(input.BouncerAddr, row.BouncerAddr)
		row.BotMode, row.Enabled = valueOr(input.BotMode, row.BotMode), valueOr(input.Enabled, row.Enabled)
		row.Pass = valueOr(input.Pass, row.Pass)
		row.AuthPassword = valueOr(input.AuthPassword, row.AuthPassword)
		row.InviteCommand = valueOr(input.InviteCommand, row.InviteCommand)
		row.ProxyID = valueOr(input.ProxyID, row.ProxyID)
		if err := validateIrcNetwork(row); err != nil {
			return err
		}
		if err := saveIrcNetwork(ctx, tx, row, false); err != nil {
			return err
		}
		if input.Channels != nil {
			channels, err := ircChannelRows(*input.Channels)
			if err != nil {
				return err
			}
			if err := replaceIrcChannels(ctx, tx, row.ID, channels); err != nil {
				return err
			}
		}
		return publishIrcChange(ctx, tx, audit, id, "updated")
	})
	if err != nil {
		return nil, err
	}
	app.wakeIRC()
	return app.GetIrcNetwork(ctx, id)
}

func (app *Service) DeleteIrcNetwork(ctx context.Context, id, tag string) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := readIrcNetwork(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkIrcTag(row, tag); err != nil {
			return err
		}
		if err := tx.Catalog.IrcNetwork.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		return publishIrcChange(ctx, tx, audit, id, "deleted")
	})
	if err == nil {
		app.wakeIRC()
	}
	return err
}

func checkIrcTag(row *ent.IrcNetwork, tag string) error {
	if tag == "" {
		return problem(428, "precondition_required", "Send the network ETag in If-Match.")
	}
	current := versionTag(row.Version)
	for match := range strings.SplitSeq(tag, ",") {
		if strings.TrimSpace(match) == current {
			return nil
		}
	}
	return problem(412, "precondition_failed", "The IRC network changed. Reload it and try again.")
}

// InjectIndexerAnnounce runs raw announce lines through an indexer's IRC
// definition and the same store path as live announces (ACQ-145).
func (app *Service) InjectIndexerAnnounce(ctx context.Context, id string, input IRCAnnounceInput) (IRCAnnounces, error) {
	out := IRCAnnounces{Announces: []IRCAnnounce{}}
	row, err := ReadIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return out, err
	}
	if row.IrcDefinitionID == "" {
		return out, problem(422, "validation_failed", "Choose an IRC definition for this indexer first.")
	}
	def, _, err := IRCDefinitionByID(ctx, app.store.Catalog, row.IrcDefinitionID)
	if err != nil {
		return out, problem(422, "definition_error", "The indexer's IRC definition is not available.")
	}
	channel := def.IRC.Channels[0].Name
	if input.Channel != nil && *input.Channel != "" {
		if _, ok := def.Channel(*input.Channel); !ok {
			return out, problem(400, "validation_failed", "Choose one of the definition's channels.")
		}
		channel = *input.Channel
	}
	b, _ := ircBinding(row, &ent.IrcChannel{Name: channel}, def)
	n := irc.Network{ID: "inject", Name: "inject"}
	items, incomplete := irc.Inject(n, b, input.Lines, time.Now())
	out.Incomplete = incomplete
	dry := valueOr(input.DryRun, false)
	for _, item := range items {
		fresh := false
		if !dry {
			if fresh, err = app.storeAnnounce(ctx, lease.Lease{}, item); err != nil {
				return out, err
			}
		}
		out.Announces = append(out.Announces, IRCAnnounce{Item: item, Fresh: fresh})
	}
	return out, nil
}

type IRCDefinitions struct {
	FeedCommit *string
	Items      []IRCDefinition
}

type IRCDefinition struct {
	ID                    string
	Definition            *irc.Definition
	CardigannID, NativeID string
}

type IRCNetworkInput struct {
	Name, Server, Nick, TLSPin, AuthAccount, BouncerAddr *string
	Pass, AuthPassword, InviteCommand                    *string
	Port                                                 *int
	TLS, BotMode, Enabled                                *bool
	AuthMechanism                                        *ircnetwork.AuthMechanism
	ProxyID                                              **string
	Channels                                             *[]IRCChannelInput
}

type IRCChannelInput struct {
	Name, IndexerID string
	Key             *string
	Enabled         *bool
	Announcers      *[]string
}

type IRCAnnounceInput struct {
	Channel *string
	Lines   []string
	DryRun  *bool
}

type IRCAnnounces struct {
	Announces  []IRCAnnounce
	Incomplete int
}

type IRCAnnounce struct {
	Item  irc.Announced
	Fresh bool
}
