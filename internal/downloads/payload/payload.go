// Package payload defines the typed grab payload a download client receives
// (05-downloads DLD-019) and the DDL-ready link-group and grab-time resolve
// contracts (03-acquisition ACQ-153, ACQ-156, ACQ-157; 14-roadmap RDM-006
// item 6).
//
// A payload is one of TorrentFile, Magnet, NZB or LinkGroups. Every variant is
// secret-bearing and renders only its kind and size through fmt, slog and the
// encoding packages. DDL is a phase 3 protocol: LinkGroups and the resolve step
// exist so that P3 adds a client and host resolvers without changing this
// interface, but Deliverable rejects LinkGroups with ErrDDLInactive and no
// production code path constructs them.
package payload

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/gpdl49/bonnyread/internal/store/model"
)

// Kind names a payload variant. Values match ACQ-126's payload kinds, with
// link_groups standing for the DDL plan's input.
type Kind string

const (
	KindTorrentFile Kind = "torrent_file"
	KindMagnet      Kind = "magnet"
	KindNZB         Kind = "nzb"
	KindLinkGroups  Kind = "link_groups"
)

// ProtocolDDL is the P3 protocol a LinkGroups payload belongs to. It is local
// to this package: no release, indexer or client row uses it in P1.
const ProtocolDDL model.ReleaseProtocol = "ddl"

// Protocol returns the release protocol a payload kind belongs to.
func (k Kind) Protocol() model.ReleaseProtocol {
	switch k {
	case KindTorrentFile, KindMagnet:
		return model.ProtocolTorrent
	case KindNZB:
		return model.ProtocolUsenet
	case KindLinkGroups:
		return ProtocolDDL
	}
	return ""
}

var (
	// ErrDDLInactive is returned for a LinkGroups payload until the P3 DDL
	// client exists. Callers treat it as a rejected add, never as a retry.
	ErrDDLInactive = errors.New("DDL payloads are not enabled in this release")
	// ErrInvalid reports a payload that fails validation. Its message never
	// includes the payload value.
	ErrInvalid   = errors.New("invalid download payload")
	errSerialise = errors.New("payload secrets cannot be serialised")
)

// Payload is the closed union carried by AddRequest.Payload (DLD-019).
type Payload interface {
	Kind() Kind
	// Validate checks the shape of the payload without network access.
	Validate() error
	sealed()
}

// TorrentFile is torrent metainfo. Its announce URLs may carry a passkey.
type TorrentFile struct{ Metainfo Secret }

// Magnet is a magnet URI. Its tracker parameters may carry a passkey.
type Magnet struct{ URI Secret }

// NZB is an NZB document as fetched from the indexer.
type NZB struct{ Document Secret }

// LinkGroups is a DDL release's download: alternative groups of host links,
// each covering part or all of the release (ACQ-153). It is resolved at grab
// time into a Plan (ACQ-156).
type LinkGroups struct{ Groups []LinkGroup }

func (TorrentFile) Kind() Kind { return KindTorrentFile }
func (Magnet) Kind() Kind      { return KindMagnet }
func (NZB) Kind() Kind         { return KindNZB }
func (LinkGroups) Kind() Kind  { return KindLinkGroups }

func (TorrentFile) sealed() {}
func (Magnet) sealed()      {}
func (NZB) sealed()         {}
func (LinkGroups) sealed()  {}

func (p TorrentFile) Validate() error {
	// Full metainfo validation is acquisition's (ACQ-130); this rejects only
	// what no torrent client accepts.
	if p.Metainfo.IsZero() || p.Metainfo.value[0] != 'd' {
		return invalid(KindTorrentFile, "metainfo is not a bencoded dictionary")
	}
	return nil
}

func (p Magnet) Validate() error {
	if !IsMagnet(p.URI.Reveal()) {
		return invalid(KindMagnet, "not a magnet URI with an xt parameter")
	}
	return nil
}

func (p NZB) Validate() error {
	if len(bytes.TrimSpace(p.Document.value)) == 0 {
		return invalid(KindNZB, "empty document")
	}
	return nil
}

func (p LinkGroups) Validate() error {
	if len(p.Groups) == 0 {
		return invalid(KindLinkGroups, "no link groups")
	}
	for i, group := range p.Groups {
		if err := group.validate(); err != nil {
			return fmt.Errorf("group %d: %w", i, err)
		}
	}
	return nil
}

// IsMagnet reports whether raw is a magnet URI with an exact-topic parameter.
// It matches qbittorrent.Magnet.
func IsMagnet(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "magnet" && u.Host == "" && u.Opaque == "" && u.Fragment == "" &&
		u.Query().Get("xt") != ""
}

// FromFetched wraps the bytes the current grab path fetches for a release of
// the given protocol. For torrents it keeps the existing rule: data that
// starts with "magnet:?" (any case) is a magnet, because an indexer's grab URL
// may redirect to one; anything else is metainfo. It never yields LinkGroups.
func FromFetched(protocol model.ReleaseProtocol, data []byte) (Payload, error) {
	switch protocol {
	case model.ProtocolTorrent:
		const prefix = "magnet:?"
		if len(data) >= len(prefix) && bytes.EqualFold(data[:len(prefix)], []byte(prefix)) {
			return Magnet{URI: NewSecretBytes(data)}, nil
		}
		return TorrentFile{Metainfo: NewSecretBytes(data)}, nil
	case model.ProtocolUsenet:
		return NZB{Document: NewSecretBytes(data)}, nil
	}
	return nil, fmt.Errorf("%w: unsupported protocol %q", ErrInvalid, protocol)
}

// Deliverable reports whether a payload may be sent to a client in this
// release: it validates the payload and keeps DDL inactive.
func Deliverable(p Payload) error {
	if p == nil {
		return fmt.Errorf("%w: missing payload", ErrInvalid)
	}
	if p.Kind() == KindLinkGroups {
		return ErrDDLInactive
	}
	return p.Validate()
}

// AddRequest is the client-facing add contract (DLD-017, DLD-019): the
// marker the client item is matched back by and the typed payload.
type AddRequest struct {
	Marker  string
	Payload Payload
}

// Validate checks the marker and that the payload is deliverable.
func (r AddRequest) Validate() error {
	if strings.TrimSpace(r.Marker) == "" || strings.ContainsAny(r.Marker, "\x00\r\n") {
		return fmt.Errorf("%w: invalid marker", ErrInvalid)
	}
	return Deliverable(r.Payload)
}

func invalid(kind Kind, reason string) error {
	return fmt.Errorf("%w: %s: %s", ErrInvalid, kind, reason)
}

// summary is the public rendering of every payload variant.
type summary struct {
	Kind  Kind `json:"kind"`
	Bytes int  `json:"bytes,omitempty"`
	Count int  `json:"groups,omitempty"`
}

func summarise(p Payload) summary {
	switch v := p.(type) {
	case TorrentFile:
		return summary{Kind: v.Kind(), Bytes: v.Metainfo.Len()}
	case Magnet:
		return summary{Kind: v.Kind(), Bytes: v.URI.Len()}
	case NZB:
		return summary{Kind: v.Kind(), Bytes: v.Document.Len()}
	case LinkGroups:
		return summary{Kind: v.Kind(), Count: len(v.Groups)}
	}
	return summary{}
}

func (s summary) String() string {
	if s.Kind == KindLinkGroups {
		return fmt.Sprintf("payload{%s groups=%d}", s.Kind, s.Count)
	}
	return fmt.Sprintf("payload{%s bytes=%d}", s.Kind, s.Bytes)
}

func (s summary) LogValue() slog.Value {
	if s.Kind == KindLinkGroups {
		return slog.GroupValue(slog.String("kind", string(s.Kind)), slog.Int("groups", s.Count))
	}
	return slog.GroupValue(slog.String("kind", string(s.Kind)), slog.Int("bytes", s.Bytes))
}

func (p TorrentFile) String() string               { return summarise(p).String() }
func (p Magnet) String() string                    { return summarise(p).String() }
func (p NZB) String() string                       { return summarise(p).String() }
func (p LinkGroups) String() string                { return summarise(p).String() }
func (p TorrentFile) GoString() string             { return p.String() }
func (p Magnet) GoString() string                  { return p.String() }
func (p NZB) GoString() string                     { return p.String() }
func (p LinkGroups) GoString() string              { return p.String() }
func (p TorrentFile) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(p.String())) }
func (p Magnet) Format(f fmt.State, _ rune)        { _, _ = f.Write([]byte(p.String())) }
func (p NZB) Format(f fmt.State, _ rune)           { _, _ = f.Write([]byte(p.String())) }
func (p LinkGroups) Format(f fmt.State, _ rune)    { _, _ = f.Write([]byte(p.String())) }
func (p TorrentFile) LogValue() slog.Value         { return summarise(p).LogValue() }
func (p Magnet) LogValue() slog.Value              { return summarise(p).LogValue() }
func (p NZB) LogValue() slog.Value                 { return summarise(p).LogValue() }
func (p LinkGroups) LogValue() slog.Value          { return summarise(p).LogValue() }
func (p TorrentFile) MarshalJSON() ([]byte, error) { return marshalSummary(p) }
func (p Magnet) MarshalJSON() ([]byte, error)      { return marshalSummary(p) }
func (p NZB) MarshalJSON() ([]byte, error)         { return marshalSummary(p) }
func (p LinkGroups) MarshalJSON() ([]byte, error)  { return marshalSummary(p) }
