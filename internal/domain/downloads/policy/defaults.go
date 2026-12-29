package policy

import (
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
)

// Default policy IDs. They are stable so that seeding is idempotent and an
// upgrade can tell a default row from a user's own.
const (
	DefaultMetadataID       = "default-metadata"
	DefaultStallPublicID    = "default-no-progress-public"
	DefaultStallPrivateID   = "default-no-progress-private"
	DefaultUnregisteredID   = "default-unregistered"
	DefaultSlowSpeedID      = "default-slow-speed"
	DefaultSlowETAID        = "default-slow-eta"
	DefaultBlackholeAgeID   = "default-blackhole-max-age"
	DefaultNeedsUserBlockID = "default-import-blocked-needs-user"
)

const (
	hour = int64(3600)
	day  = 24 * hour
)

// Defaults is the DLD-059 fresh-installation policy set [OPN-012]. The
// values are rows, not constants: users tune or disable them.
func Defaults() []Policy {
	torrent := []dlclient.Protocol{dlclient.Torrent}
	return []Policy{
		{ID: DefaultMetadataID, Name: "Magnet metadata stuck", Enabled: true, Priority: 100, Condition: Metadata,
			Scope: Scope{Protocols: torrent, Privacy: PrivacyAny}, AfterSeconds: hour,
			Action: Fail, ActionParams: ActionParams{Blocklist: true, Search: true}},
		{ID: DefaultStallPublicID, Name: "Public torrent stalled", Enabled: true, Priority: 100, Condition: NoProgress,
			Scope: Scope{Protocols: torrent, Privacy: PrivacyPublic}, AfterSeconds: 6 * hour,
			Params: Params{MinProgressBytes: DefaultMinProgress},
			Action: Fail, ActionParams: ActionParams{Blocklist: true, Search: true, ClientDisposition: DispositionRemoveData}},
		{ID: DefaultStallPrivateID, Name: "Private torrent stalled", Enabled: true, Priority: 90, Condition: NoProgress,
			Scope: Scope{Protocols: torrent, Privacy: PrivacyPrivate}, AfterSeconds: day,
			Params: Params{MinProgressBytes: DefaultMinProgress},
			Action: Fail, ActionParams: ActionParams{Blocklist: true, Search: true, ClientDisposition: DispositionKeep}},
		{ID: DefaultUnregisteredID, Name: "Unregistered while downloading", Enabled: true, Priority: 100, Condition: Unregistered,
			Scope: Scope{Protocols: torrent}, AfterSeconds: hour,
			Action: Fail, ActionParams: ActionParams{Blocklist: true, Search: true}},
		{ID: DefaultSlowSpeedID, Name: "Slow download", Enabled: false, Priority: 50, Condition: SlowSpeed,
			Scope: Scope{Protocols: []dlclient.Protocol{dlclient.Torrent, dlclient.Usenet}}, AfterSeconds: 2 * hour,
			Params: Params{MinSpeed: 100 << 10, WindowSeconds: DefaultSpeedWindow, IgnoreWhenAltSpeed: true},
			Action: Notify},
		{ID: DefaultSlowETAID, Name: "Long ETA", Enabled: false, Priority: 50, Condition: SlowETA,
			Scope: Scope{Protocols: []dlclient.Protocol{dlclient.Torrent, dlclient.Usenet}}, AfterSeconds: 2 * hour,
			Params: Params{MaxETA: 2 * day}, Action: Notify},
		{ID: DefaultBlackholeAgeID, Name: "Blackhole download not picked up", Enabled: true, Priority: 100, Condition: MaxAge,
			Scope: Scope{Blackhole: true}, AfterSeconds: 7 * day, Action: Notify},
		{ID: DefaultNeedsUserBlockID, Name: "Import needs the user", Enabled: true, Priority: 100, Condition: ImportBlocked,
			Params: Params{ReasonClass: "needs_user"}, AfterSeconds: 0, Action: Notify},
	}
}
