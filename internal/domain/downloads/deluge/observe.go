package deluge

import (
	"context"
	"errors"
	"path"
	"strings"
)

var (
	ErrNotFound           = errors.New("selected Deluge torrent absent")
	ErrResumePrecondition = errors.New("Deluge resume precondition not met")
	ErrResumeUnknown      = errors.New("Deluge resume outcome unknown")
)

// Observation describes one selected torrent. Empty strings and nil pointers
// indicate unavailable fields. Progress is the current task's fraction, which
// may describe checking or moving. Finished reports Deluge's is_finished flag.
type Observation struct {
	Hash     string
	Name     string
	State    string
	SavePath string
	Progress *float64
	Finished *bool
	Private  *bool
}

type statusRow struct {
	Name        string   `json:"name"`
	State       string   `json:"state"`
	Location    string   `json:"download_location"`
	Progress    *float64 `json:"progress"`
	Finished    *bool    `json:"is_finished"`
	Private     *bool    `json:"private"`
	PieceLength *int64   `json:"piece_length"`
}

// Lookup returns ErrNotFound only for a successful empty selection.
func (s *Session) Lookup(ctx context.Context, hash string) (Observation, error) {
	if !hashPattern.MatchString(hash) {
		return Observation{}, ErrConfig
	}
	id := strings.ToLower(hash)
	params := []any{
		map[string][]string{"id": {id}},
		[]string{"name", "state", "download_location", "progress", "is_finished", "private", "piece_length"},
	}
	var rows map[string]*statusRow
	_, err := s.client.call(ctx, s.cookie, "core.get_torrents_status", params, &rows)
	if err != nil {
		return Observation{}, err
	}
	if len(rows) == 0 {
		return Observation{}, ErrNotFound
	}
	row := rows[id]
	if len(rows) != 1 || row == nil {
		return Observation{}, ErrResponse
	}
	if row.Progress != nil {
		if *row.Progress < 0 || *row.Progress > 100 {
			return Observation{}, ErrResponse
		}
		*row.Progress /= 100
	}
	// Deluge returns false for private before metadata is available and
	// zero for piece_length. A positive piece length requires metadata.
	if row.PieceLength == nil || *row.PieceLength == 0 {
		row.Private = nil
	} else if *row.PieceLength < 0 {
		return Observation{}, ErrResponse
	}
	return Observation{
		Hash: id, Name: row.Name, State: row.State, SavePath: row.Location,
		Progress: row.Progress, Finished: row.Finished, Private: row.Private,
	}, nil
}

// ResumePaused requires the caller's managed hash and expected absolute POSIX
// download directory. Lookup and resume are separate RPCs; the caller owns
// lifecycle serialization. A successful reply acknowledges the request.
// Observe the torrent again to establish its subsequent state.
func (s *Session) ResumePaused(ctx context.Context, hash, expectedDir string) error {
	if !path.IsAbs(expectedDir) || path.Clean(expectedDir) != expectedDir || strings.ContainsAny(expectedDir, "\x00\r\n") {
		return ErrConfig
	}
	t, err := s.Lookup(ctx, hash)
	if err != nil {
		return err
	}
	if t.SavePath != expectedDir || t.State != "Paused" || t.Finished == nil || *t.Finished {
		return ErrResumePrecondition
	}
	_, err = s.client.call(ctx, s.cookie, "core.resume_torrent", []any{t.Hash}, nil)
	if err != nil {
		return errors.Join(ErrResumeUnknown, err)
	}
	return nil
}
