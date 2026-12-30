package api

import (
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircnetwork"
)

func IRCDefinitionList(result managed.IRCDefinitions) gen.IrcDefinitionList {
	out := gen.IrcDefinitionList{FeedCommit: result.FeedCommit, Items: []gen.IrcDefinition{}}
	for _, entry := range result.Items {
		def := entry.Definition
		item := gen.IrcDefinition{
			Id: entry.ID, Name: def.Name, Network: def.IRC.Network, Server: def.IRC.Server, Port: def.IRC.Port, Tls: def.IRC.TLS,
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

		if entry.CardigannID != "" {
			item.CardigannId = &entry.CardigannID
		}
		if entry.NativeID != "" {
			item.NativeId = &entry.NativeID
		}
		out.Items = append(out.Items, item)
	}
	return out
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
func IRCNetworkResource(row *ent.IrcNetwork) gen.IrcNetwork {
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
		out.ProxyId = nullable.NewNullableWithValue(uuid.MustParse(*row.ProxyID))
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
func IRCAnnounceResult(value managed.IRCAnnounces) gen.IrcAnnounceResult {
	result := gen.IrcAnnounceResult{Incomplete: value.Incomplete, Announces: []gen.IrcAnnounce{}}
	for _, item := range value.Announces {
		result.Announces = append(result.Announces, ircAnnounceResource(item.Item, item.Fresh))
	}
	return result
}

func IRCNetworkCreate(in gen.IrcNetworkCreate) managed.IRCNetworkInput {
	return IRCNetworkUpdate(gen.IrcNetworkUpdate{
		Name: &in.Name, Server: &in.Server, Nick: &in.Nick, Port: in.Port, Tls: in.Tls, TlsPin: in.TlsPin,
		AuthMechanism: in.AuthMechanism, AuthAccount: in.AuthAccount, BouncerAddr: in.BouncerAddr,
		BotMode: in.BotMode, Enabled: in.Enabled, Pass: in.Pass, AuthPassword: in.AuthPassword,
		InviteCommand: in.InviteCommand, ProxyId: in.ProxyId, Channels: in.Channels,
	})
}

func IRCNetworkUpdate(in gen.IrcNetworkUpdate) managed.IRCNetworkInput {
	result := managed.IRCNetworkInput{
		Name: in.Name, Server: in.Server, Nick: in.Nick, Port: in.Port, TLS: in.Tls, TLSPin: in.TlsPin,
		AuthAccount: in.AuthAccount, BouncerAddr: in.BouncerAddr, BotMode: in.BotMode, Enabled: in.Enabled,
		Pass: ircSecret(in.Pass), AuthPassword: ircSecret(in.AuthPassword), InviteCommand: ircSecret(in.InviteCommand),
	}
	if in.AuthMechanism != nil {
		auth := ircnetwork.AuthMechanism(*in.AuthMechanism)
		result.AuthMechanism = &auth
	}
	if in.ProxyId.IsSpecified() {
		var proxy *string
		if id, err := in.ProxyId.Get(); err == nil {
			value := id.String()
			proxy = &value
		}
		result.ProxyID = &proxy
	}
	if in.Channels != nil {
		channels := make([]managed.IRCChannelInput, 0, len(*in.Channels))
		for _, ch := range *in.Channels {
			channels = append(channels, managed.IRCChannelInput{
				Name: ch.Name, IndexerID: ch.IndexerId.String(), Enabled: ch.Enabled,
				Announcers: ch.Announcers, Key: ircSecret(ch.Key),
			})
		}
		result.Channels = &channels
	}
	return result
}

func ircSecret(value nullable.Nullable[string]) *string {
	if !value.IsSpecified() {
		return nil
	}
	secret, _ := value.Get()
	return &secret
}
