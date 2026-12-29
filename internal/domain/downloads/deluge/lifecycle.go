package deluge

import (
	"bytes"
	"context"
	"errors"
	"math"
	"path"
	"strings"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
)

// Version returns the version string of the connected daemon (daemon.info).
func (s *Session) Version(ctx context.Context) (string, error) {
	var version string
	if _, err := s.client.call(ctx, s.cookie, "daemon.info", []any{}, &version); err != nil {
		return "", err
	}
	if version == "" || strings.IndexFunc(version, unicode.IsControl) >= 0 || len(version) > 64 {
		return "", ErrResponse
	}
	return version, nil
}

// ErrDisconnected reports a Web UI that is not connected to a daemon.
var ErrDisconnected = errors.New("Deluge Web UI is not connected to a daemon")

// Health checks that the Web UI is connected to its daemon.
func (s *Session) Health(ctx context.Context) error {
	var connected bool
	if _, err := s.client.call(ctx, s.cookie, "web.connected", []any{}, &connected); err != nil {
		return err
	}
	if !connected {
		return ErrDisconnected
	}
	return nil
}

// Status is one torrent of a lifecycle listing. Pointers are nil when the
// daemon did not report the field. Private is nil until metadata arrives.
type Status struct {
	Hash, Name, State, SavePath string
	Progress                    *float64
	Finished, Private           *bool
	// Ratio is zero when Deluge reports none (-1).
	Ratio                                   float64
	SeedingTime, Done, Wanted, Seeds, Peers int64
	// Payload rates in bytes per second (DLD-021).
	DownRate, UpRate int64
	// ETA is in seconds: zero when Deluge has none, and -1 when it exceeds
	// Deluge's one-year cap.
	ETA int64
	// SinceTransfer is the seconds since the last payload transfer, or nil
	// when there has been none or the daemon does not report it.
	SinceTransfer *int64
	// Tracker is empty when the daemon did not report a tracker status.
	Tracker tracker.Status
}

type lifecycleRow struct {
	Name        string   `json:"name"`
	State       string   `json:"state"`
	Location    string   `json:"download_location"`
	Progress    *float64 `json:"progress"`
	Finished    *bool    `json:"is_finished"`
	Private     *bool    `json:"private"`
	PieceLength *int64   `json:"piece_length"`
	Ratio       *float64 `json:"ratio"`
	SeedingTime *int64   `json:"seeding_time"`
	Done        *int64   `json:"total_done"`
	Wanted      *int64   `json:"total_wanted"`
	Seeds       *int64   `json:"num_seeds"`
	Peers       *int64   `json:"num_peers"`

	DownRate      *int64  `json:"download_payload_rate"`
	UpRate        *int64  `json:"upload_payload_rate"`
	ETA           *int64  `json:"eta"`
	SinceTransfer *int64  `json:"time_since_transfer"`
	TrackerStatus *string `json:"tracker_status"`
}

var lifecycleFields = []string{"name", "state", "download_location", "progress", "is_finished", "private", "piece_length",
	"ratio", "seeding_time", "total_done", "total_wanted", "num_seeds", "num_peers",
	"download_payload_rate", "upload_payload_rate", "eta", "time_since_transfer", "tracker_status"}

// Statuses lists one torrent by its v1 info hash, or every torrent when hash
// is empty. A missing selected torrent yields an empty list.
func (s *Session) Statuses(ctx context.Context, hash string) ([]Status, error) {
	filter := map[string][]string{}
	if hash != "" {
		if !hashPattern.MatchString(hash) {
			return nil, ErrConfig
		}
		hash = strings.ToLower(hash)
		filter["id"] = []string{hash}
	}
	var rows map[string]*lifecycleRow
	if _, err := s.client.call(ctx, s.cookie, "core.get_torrents_status", []any{filter, lifecycleFields}, &rows); err != nil {
		return nil, err
	}
	found := make([]Status, 0, len(rows))
	for id, row := range rows {
		if row == nil || !hashPattern.MatchString(id) || id != strings.ToLower(id) || (hash != "" && id != hash) || row.State == "" {
			return nil, ErrResponse
		}
		status, err := row.status(id)
		if err != nil {
			return nil, err
		}
		found = append(found, status)
	}
	return found, nil
}

func (row *lifecycleRow) status(id string) (Status, error) {
	status := Status{Hash: id, Name: row.Name, State: row.State, SavePath: row.Location, Finished: row.Finished}
	if row.Progress != nil {
		if *row.Progress < 0 || *row.Progress > 100 || math.IsNaN(*row.Progress) {
			return Status{}, ErrResponse
		}
		progress := *row.Progress / 100
		status.Progress = &progress
	}
	// Deluge reports private=false before metadata, with a zero piece length.
	if row.PieceLength != nil && *row.PieceLength > 0 {
		status.Private = row.Private
	} else if row.PieceLength != nil && *row.PieceLength < 0 {
		return Status{}, ErrResponse
	}
	if row.Ratio != nil && *row.Ratio > 0 && !math.IsInf(*row.Ratio, 0) {
		status.Ratio = *row.Ratio
	}
	for _, field := range []struct {
		value *int64
		into  *int64
	}{{row.SeedingTime, &status.SeedingTime}, {row.Done, &status.Done}, {row.Wanted, &status.Wanted}, {row.Seeds, &status.Seeds}, {row.Peers, &status.Peers},
		{row.DownRate, &status.DownRate}, {row.UpRate, &status.UpRate}} {
		if field.value == nil {
			continue
		}
		if *field.value < 0 {
			// Deluge reports -1 seeds or peers before the first announce.
			continue
		}
		*field.into = *field.value
	}
	if row.ETA != nil {
		status.ETA = max(*row.ETA, -1)
	}
	// Deluge reports -1 before the first transfer.
	if row.SinceTransfer != nil && *row.SinceTransfer >= 0 {
		status.SinceTransfer = row.SinceTransfer
	}
	if row.TrackerStatus != nil {
		status.Tracker = trackerStatus(*row.TrackerStatus)
	}
	return status, nil
}

// trackerStatus classifies Deluge 2's tracker_status text (DLD-005). Deluge
// writes "Announce OK", "Announce Sent", "Warning: ..." and "Error: ...".
// "Announce Sent" has no reply yet, so it is no verdict. A warning is a
// successful announce; its text embeds the torrent name, which must not be
// classified.
func trackerStatus(message string) tracker.Status {
	if reason, failed := strings.CutPrefix(message, "Error:"); failed {
		if status := tracker.Classify(reason); status != tracker.Unknown {
			return status
		}
		return tracker.Down
	}
	if message == "Announce OK" || strings.HasPrefix(message, "Warning:") {
		return tracker.OK
	}
	return tracker.Unknown
}

func validDir(dir string) bool {
	return path.IsAbs(dir) && dir != "/" && path.Clean(dir) == dir && strings.IndexFunc(dir, unicode.IsControl) < 0 && !strings.Contains(dir, "\\")
}

// addOptions starts the torrent at once in dir. Deluge applies the location
// before the torrent starts, so no payload is written elsewhere.
func addOptions(dir string) map[string]any {
	return map[string]any{
		"download_location": dir,
		"add_paused":        false,
		"move_completed":    false,
		"remove_at_ratio":   false,
	}
}

// AddFileTo validates metainfo, refuses a torrent the daemon already has and
// submits the original bytes to start in dir. It returns the v1 info hash.
// After ErrUnknown, observe by hash; never replay the add.
func (s *Session) AddFileTo(ctx context.Context, payload []byte, dir string) (string, error) {
	if !validDir(dir) {
		return "", ErrConfig
	}
	verified, err := metainfo.Identify(bytes.NewReader(payload))
	if err != nil {
		return "", errors.Join(ErrConfig, err)
	}
	return s.addFile(ctx, verified.Bytes, verified.Hash, addOptions(dir))
}

// AddMagnetTo submits a magnet URI, trackers included, to start in dir.
func (s *Session) AddMagnetTo(ctx context.Context, uri, dir string) (string, error) {
	hash, ok := metainfo.MagnetHash(uri)
	if !ok || !validDir(dir) {
		return "", ErrConfig
	}
	return s.add(ctx, hash, "core.add_torrent_magnet", []any{uri, addOptions(dir)})
}

// Remove deletes the torrent, and its data when removeData is set. An absent
// torrent is already removed.
func (s *Session) Remove(ctx context.Context, hash string, removeData bool) error {
	if _, err := s.Lookup(ctx, hash); errors.Is(err, ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	var removed bool
	if _, err := s.client.call(ctx, s.cookie, "core.remove_torrent", []any{strings.ToLower(hash), removeData}, &removed); err != nil {
		return err
	}
	if !removed {
		return ErrRPC
	}
	return nil
}

// FreeSpace returns the default download location and its free bytes. Free
// is nil when the daemon cannot report it.
func (s *Session) FreeSpace(ctx context.Context) (string, *int64, error) {
	var location string
	if _, err := s.client.call(ctx, s.cookie, "core.get_config_value", []any{"download_location"}, &location); err != nil {
		return "", nil, err
	}
	if !path.IsAbs(location) {
		return "", nil, ErrResponse
	}
	var free int64
	if _, err := s.client.call(ctx, s.cookie, "core.get_free_space", []any{location}, &free); err != nil || free < 0 {
		return location, nil, nil
	}
	return location, &free, nil
}
