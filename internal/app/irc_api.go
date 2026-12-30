package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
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
func (app *App) ListIrcDefinitions(ctx context.Context) (gen.IrcDefinitionList, error) {
	out := gen.IrcDefinitionList{Items: []gen.IrcDefinition{}}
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
		item := gen.IrcDefinition{
			Id: d.DefID, Name: def.Name, Network: def.IRC.Network, Server: def.IRC.Server, Port: def.IRC.Port, Tls: def.IRC.TLS,
			Channels: []gen.IrcDefinitionChannel{}, Settings: ircSettings(def.Settings), NetworkSettings: ircSettings(def.IRC.Settings),
		}
		if def.Description != "" {
			item.Description = &def.Description
		}
		if def.Privacy != "" {
			item.Privacy = &def.Privacy
		}
		if len(def.URLs) > 0 {
			urls := slices.Clone(def.URLs)
			item.Urls = &urls
		}
		if def.IRC.Auth != nil && def.IRC.Auth.Mechanism != "" {
			mechanism := def.IRC.Auth.Mechanism
			item.AuthMechanism = &mechanism
		}
		for _, ch := range def.IRC.Channels {
			item.Channels = append(item.Channels, gen.IrcDefinitionChannel{Name: ch.Name, Announcers: append([]string{}, ch.Announcers...)})
		}
		if alias, ok := irc.AliasForIRC(d.DefID); ok {
			if alias.Cardigann != "" {
				id := alias.Cardigann
				item.CardigannId = &id
			}
			if alias.Native != "" {
				id := alias.Native
				item.NativeId = &id
			}
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

func ircSettings(in []irc.Setting) []gen.IrcDefinitionSetting {
	out := make([]gen.IrcDefinitionSetting, 0, len(in))
	for _, s := range in {
		item := gen.IrcDefinitionSetting{Name: s.Name, Type: s.Type, Required: s.Required}
		if s.Label != "" {
			item.Label = &s.Label
		}
		if s.Help != "" {
			item.Help = &s.Help
		}
		if s.Default != "" {
			item.Default = &s.Default
		}
		out = append(out, item)
	}
	return out
}

func readIrcNetwork(ctx context.Context, catalog *ent.Client, id string) (*ent.IrcNetwork, error) {
	row, err := catalog.IrcNetwork.Query().Where(ircnetwork.IDEQ(id)).
		WithChannels(func(q *ent.IrcChannelQuery) { q.Order(ent.Asc(ircchannel.FieldName), ent.Asc(ircchannel.FieldID)) }).Only(ctx)
	return row, notFound(err, "IRC network not found.")
}

func (app *App) ListIrcNetworks(ctx context.Context) (gen.IrcNetworkList, error) {
	rows, err := app.store.Catalog.IrcNetwork.Query().
		WithChannels(func(q *ent.IrcChannelQuery) { q.Order(ent.Asc(ircchannel.FieldName), ent.Asc(ircchannel.FieldID)) }).
		Order(ent.Asc(ircnetwork.FieldName), ent.Asc(ircnetwork.FieldID)).All(ctx)
	out := gen.IrcNetworkList{Items: []gen.IrcNetwork{}}
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		out.Items = append(out.Items, ircNetworkResource(row))
	}
	return out, nil
}

func (app *App) GetIrcNetwork(ctx context.Context, id string) (gen.IrcNetwork, string, error) {
	row, err := readIrcNetwork(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.IrcNetwork{}, "", err
	}
	return ircNetworkResource(row), httpapi.NamingETag(row.Version), nil
}

func ircNetworkResource(row *ent.IrcNetwork) gen.IrcNetwork {
	out := gen.IrcNetwork{
		Id: uuid.MustParse(row.ID), Version: row.Version, Name: row.Name, Server: row.Server, Port: row.Port, Tls: row.TLS,
		Nick: row.Nick, AuthMechanism: gen.IrcAuthMechanism(row.AuthMechanism), Enabled: row.Enabled,
		PassSet: row.Pass != "", AuthPasswordSet: row.AuthPassword != "", InviteCommandSet: row.InviteCommand != "",
		Channels: []gen.IrcChannel{}, BotMode: &row.BotMode,
		Status: gen.IrcNetworkStatus{State: row.State},
	}
	if row.TLSPin != "" {
		out.TlsPin = &row.TLSPin
	}
	if row.AuthAccount != "" {
		out.AuthAccount = &row.AuthAccount
	}
	if row.BouncerAddr != "" {
		out.BouncerAddr = &row.BouncerAddr
	}
	if row.ProxyID != nil {
		out.ProxyId = outboundID(row.ProxyID)
	}
	if row.HolderNode != "" {
		out.Status.HolderNode = &row.HolderNode
	}
	if row.StateError != "" {
		out.Status.Error = &row.StateError
	}
	if row.StateSinceMs > 0 {
		since := time.UnixMilli(row.StateSinceMs).UTC()
		out.Status.Since = &since
	}
	for _, ch := range row.Edges.Channels {
		item := gen.IrcChannel{Name: ch.Name, IndexerId: uuid.MustParse(ch.IndexerID), KeySet: ch.Key != "", Enabled: ch.Enabled,
			State: row.ChannelStates[ch.Name]}
		if row.State != string(irc.StateConnected) {
			item.State = ""
		}
		if len(ch.Announcers) > 0 {
			announcers := slices.Clone(ch.Announcers)
			item.Announcers = &announcers
		}
		out.Channels = append(out.Channels, item)
	}
	return out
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

func ircChannelRows(input []gen.IrcChannelInput) ([]ircChannelRow, error) {
	seen := map[string]bool{}
	var out []ircChannelRow
	for _, ch := range input {
		name := strings.TrimSpace(ch.Name)
		if !ircChannelPattern.MatchString(name) || len(name) > 200 {
			return nil, problem(400, "validation_failed", "Enter channel names starting with #.")
		}
		row := ircChannelRow{name: name, indexerID: ch.IndexerId.String(), enabled: valueOr(ch.Enabled, true)}
		k := strings.ToLower(name) + "\x00" + row.indexerID
		if seen[k] {
			return nil, problem(400, "validation_failed", "List each channel once per indexer.")
		}
		seen[k] = true
		if ch.Key.IsSpecified() {
			row.keySet = true
			if !ch.Key.IsNull() {
				row.key, _ = ch.Key.Get()
			}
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

func applyIrcSecret(target *string, value interface {
	IsSpecified() bool
	IsNull() bool
	Get() (string, error)
}) {
	if !value.IsSpecified() {
		return
	}
	*target = ""
	if !value.IsNull() {
		*target, _ = value.Get()
	}
}

func publishIrcChange(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id, action string) error {
	if err := audit.Record(identity.AuditRecord{Action: "irc_network." + action, TargetType: "irc_network", TargetID: id, Outcome: auditevent.OutcomeOk}); err != nil {
		return err
	}
	return tx.Publish(ctx, "health", "irc.changed", map[string]string{"id": id, "action": action})
}

func saveIrcNetwork(ctx context.Context, tx *store.Tx, row *ent.IrcNetwork, create bool) error {
	if err := settings.CheckRefs(ctx, tx.Catalog, row.ProxyID, nil); err != nil {
		return outboundProblem(err)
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

func (app *App) CreateIrcNetwork(ctx context.Context, input gen.IrcNetworkCreate) (gen.IrcNetwork, string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return gen.IrcNetwork{}, "", err
	}
	row := &ent.IrcNetwork{
		ID: id.String(), Name: input.Name, Server: input.Server, Port: valueOr(input.Port, 6697), TLS: valueOr(input.Tls, true),
		TLSPin: valueOr(input.TlsPin, ""), Nick: input.Nick,
		AuthMechanism: ircnetwork.AuthMechanism(valueOr(input.AuthMechanism, gen.IrcAuthMechanismNone)),
		AuthAccount:   valueOr(input.AuthAccount, ""), BouncerAddr: valueOr(input.BouncerAddr, ""),
		BotMode: valueOr(input.BotMode, false), Enabled: valueOr(input.Enabled, true),
	}
	applyIrcSecret(&row.Pass, input.Pass)
	applyIrcSecret(&row.AuthPassword, input.AuthPassword)
	applyIrcSecret(&row.InviteCommand, input.InviteCommand)
	applyOutboundID(&row.ProxyID, input.ProxyId)
	if err := validateIrcNetwork(row); err != nil {
		return gen.IrcNetwork{}, "", err
	}
	channels, err := ircChannelRows(valueOr(input.Channels, nil))
	if err != nil {
		return gen.IrcNetwork{}, "", err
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
		return gen.IrcNetwork{}, "", err
	}
	app.wakeIRC()
	return app.GetIrcNetwork(ctx, row.ID)
}

func (app *App) UpdateIrcNetwork(ctx context.Context, id, tag string, input gen.IrcNetworkUpdate) (gen.IrcNetwork, string, error) {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := readIrcNetwork(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkIrcTag(row, tag); err != nil {
			return err
		}
		row.Name, row.Server, row.Port = valueOr(input.Name, row.Name), valueOr(input.Server, row.Server), valueOr(input.Port, row.Port)
		row.TLS, row.TLSPin, row.Nick = valueOr(input.Tls, row.TLS), valueOr(input.TlsPin, row.TLSPin), valueOr(input.Nick, row.Nick)
		row.AuthMechanism = ircnetwork.AuthMechanism(valueOr(input.AuthMechanism, gen.IrcAuthMechanism(row.AuthMechanism)))
		row.AuthAccount, row.BouncerAddr = valueOr(input.AuthAccount, row.AuthAccount), valueOr(input.BouncerAddr, row.BouncerAddr)
		row.BotMode, row.Enabled = valueOr(input.BotMode, row.BotMode), valueOr(input.Enabled, row.Enabled)
		applyIrcSecret(&row.Pass, input.Pass)
		applyIrcSecret(&row.AuthPassword, input.AuthPassword)
		applyIrcSecret(&row.InviteCommand, input.InviteCommand)
		applyOutboundID(&row.ProxyID, input.ProxyId)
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
		return gen.IrcNetwork{}, "", err
	}
	app.wakeIRC()
	return app.GetIrcNetwork(ctx, id)
}

func (app *App) DeleteIrcNetwork(ctx context.Context, id, tag string) error {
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
	current := httpapi.NamingETag(row.Version)
	for match := range strings.SplitSeq(tag, ",") {
		if strings.TrimSpace(match) == current {
			return nil
		}
	}
	return problem(412, "precondition_failed", "The IRC network changed. Reload it and try again.")
}

// InjectIndexerAnnounce runs raw announce lines through an indexer's IRC
// definition and the same store path as live announces (ACQ-145).
func (app *App) InjectIndexerAnnounce(ctx context.Context, id string, input gen.IrcAnnounceInject) (gen.IrcAnnounceResult, error) {
	out := gen.IrcAnnounceResult{Announces: []gen.IrcAnnounce{}}
	row, err := managed.ReadIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return out, err
	}
	if row.IrcDefinitionID == "" {
		return out, problem(422, "validation_failed", "Choose an IRC definition for this indexer first.")
	}
	def, _, err := ircDefinition(ctx, app.store.Catalog, row.IrcDefinitionID)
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
		out.Announces = append(out.Announces, ircAnnounceResource(item, fresh))
	}
	return out, nil
}

func ircAnnounceResource(item irc.Announced, fresh bool) gen.IrcAnnounce {
	a := item.Announce
	out := gen.IrcAnnounce{Title: a.ReleaseName, Key: item.Release.Key, New: fresh}
	str := func(v string) *string {
		if v == "" {
			return nil
		}
		return &v
	}
	out.TorrentId, out.Category, out.Uploader, out.AnnounceType = str(a.TorrentID), str(a.Category), str(a.Uploader), str(a.Type)
	out.Origin, out.InfoUrl = str(a.Origin), str(item.Release.Attributes[irc.AttrInfoURL])
	if a.Size > 0 {
		size := a.Size
		out.Size = &size
	}
	if len(a.Tags) > 0 {
		tags := slices.Clone(a.Tags)
		out.Tags = &tags
	}
	if a.FactorsKnown {
		down, up := float32(a.DownloadFactor), float32(a.UploadFactor)
		out.DownloadFactor, out.UploadFactor = &down, &up
	}
	return out
}
