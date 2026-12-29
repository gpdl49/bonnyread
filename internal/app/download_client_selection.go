package app

import (
	"context"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// nzbfastClientID names the NZBFast client among selection candidates.
const nzbfastClientID = "nzbfast"

// clientChoice is one selected client and, for torrents, the target identity
// the submit job checks before it calls the client.
type clientChoice struct {
	dlclient.Candidate
	target   string
	settings *ent.TorrentClient
}

// selectDownloadClients orders the configured clients for a grab (DLD-023).
// Each protocol has at most one configured client today (the torrent client
// and NZBFast), both untagged in priority group 1, so the round-robin cursor
// never moves and is not stored; the order and the fallback rule come from
// dlclient.Select, which already handles tags, overrides and groups.
func selectDownloadClients(ctx context.Context, catalog *ent.Client, protocol model.ReleaseProtocol, routing dlclient.Routing) ([]clientChoice, error) {
	var candidates []dlclient.Candidate
	choices := map[string]clientChoice{}
	settings, err := readTorrentSettings(ctx, catalog)
	if err != nil {
		return nil, err
	}
	if hasTorrentCredentials(settings) {
		c := dlclient.Candidate{ID: movieTorrentClientID, Protocol: dlclient.Torrent, Enabled: true, Priority: 1}
		candidates = append(candidates, c)
		choices[c.ID] = clientChoice{Candidate: c, target: torrentTarget(torrentConfig(settings)), settings: settings}
	}
	// NZBFast is configured at startup; the submit job verifies it.
	c := dlclient.Candidate{ID: nzbfastClientID, Protocol: dlclient.Usenet, Enabled: true, Priority: 1}
	candidates = append(candidates, c)
	choices[c.ID] = clientChoice{Candidate: c}

	routing.Protocol = dlclient.Torrent
	if protocol != model.ProtocolTorrent {
		routing.Protocol = dlclient.Usenet
	}
	ordered := dlclient.Select(candidates, routing, nil)
	out := make([]clientChoice, 0, len(ordered))
	for _, c := range ordered {
		out = append(out, choices[c.ID])
	}
	return out, nil
}
