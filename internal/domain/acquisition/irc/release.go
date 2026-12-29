package irc

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Release attribute names that carry announce facts to evaluation. They
// are read by the app's evaluation adapter (04-evaluation §3.5).
const (
	AttrOrigin         = "origin"
	AttrUploader       = "uploader"
	AttrCategory       = "category"
	AttrAnnounceType   = "announcetype"
	AttrReleaseOrigin  = "releaseorigin"
	AttrTrackerTags    = "trackertags"
	AttrDownloadFactor = "downloadvolumefactor"
	AttrUploadFactor   = "uploadvolumefactor"
	AttrTorrentID      = "torrentid"
	AttrInfoURL        = "infourl"
	AttrNetwork        = "ircnetwork"
	AttrChannel        = "ircchannel"
)

// OriginIRC is the Release origin of announces (ACQ-060).
const OriginIRC = "irc"

// Key is the release key of an announce (ACQ-140): derived from the
// tracker torrent id when the announce carries one, else sha256 of the info
// URL (or the name). Keys are 64 hex digits like every release key.
func (a Announce) Key() string {
	if a.TorrentID != "" {
		return TorrentKey(a.TorrentID)
	}
	source := a.InfoURL
	if source == "" {
		source = a.ReleaseName
	}
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

// TorrentKey is the release key for a tracker torrent id: sha256 of
// "tid:<id>". RSS uses the same key when TrackerAlias.torrent_id_extractors
// yield the id from a GUID, so RSS and IRC dedupe against each other
// (ACQ-100).
func TorrentKey(id string) string {
	sum := sha256.Sum256([]byte("tid:" + id))
	return hex.EncodeToString(sum[:])
}

// Release converts an announce into the acquisition Release (ACQ-060).
// secrets are the indexer's secret setting values: any attribute that would
// contain one is dropped, and only Download carries them.
func (a Announce) Release(priority int, network string, secrets []string) acquisition.Release {
	r := acquisition.Release{
		Protocol: model.ProtocolTorrent, Key: a.Key(), Title: a.ReleaseName, Size: a.Size,
		PublishedAt: a.ReceivedAt, Priority: priority, Download: a.DownloadURL,
		Attributes: map[string]string{AttrOrigin: OriginIRC, AttrNetwork: network, AttrChannel: a.Channel},
	}
	r.GUID = a.InfoURL
	if r.GUID == "" {
		r.GUID = r.Key
	}
	if r.Download == "" {
		r.Download = a.MagnetURI
	}
	set := func(name, value string) {
		if value == "" {
			return
		}
		for _, s := range secrets {
			if s != "" && strings.Contains(value, s) {
				return
			}
		}
		r.Attributes[name] = value
	}
	set(AttrUploader, a.Uploader)
	set(AttrCategory, a.Category)
	set(AttrAnnounceType, a.Type)
	set(AttrReleaseOrigin, a.Origin)
	set(AttrTrackerTags, strings.Join(a.Tags, ","))
	set(AttrTorrentID, a.TorrentID)
	set(AttrInfoURL, a.InfoURL)
	if r.Attributes[AttrInfoURL] == "" && a.InfoURL != "" {
		r.GUID = r.Key // the info URL carried a secret
	}
	if a.FactorsKnown {
		set(AttrDownloadFactor, strconv.FormatFloat(a.DownloadFactor, 'f', -1, 64))
		set(AttrUploadFactor, strconv.FormatFloat(a.UploadFactor, 'f', -1, 64))
	}
	return r
}
