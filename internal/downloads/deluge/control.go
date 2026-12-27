package deluge

import (
	"context"
	"strings"
)

// Pause stops one torrent (core.pause_torrent).
func (s *Session) Pause(ctx context.Context, hash string) error {
	return s.control(ctx, "core.pause_torrent", hash)
}

// Resume starts one torrent again. Unlike ResumePaused it has no managed
// directory precondition.
func (s *Session) Resume(ctx context.Context, hash string) error {
	return s.control(ctx, "core.resume_torrent", hash)
}

// Reannounce announces one torrent to its trackers now
// (core.force_reannounce).
func (s *Session) Reannounce(ctx context.Context, hash string) error {
	return s.control(ctx, "core.force_reannounce", hash)
}

func (s *Session) control(ctx context.Context, method, hash string) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	_, err := s.client.call(ctx, s.cookie, method, []any{[]string{strings.ToLower(hash)}}, nil)
	return err
}

// File is one file of a torrent.
type File struct {
	Index int
	Path  string
	Size  int64
}

type filesRow struct {
	Files *[]struct {
		Index *int   `json:"index"`
		Path  string `json:"path"`
		Size  *int64 `json:"size"`
	} `json:"files"`
	Priorities []int `json:"file_priorities"`
}

// Files lists one torrent's files; a magnet without metadata has none. It
// returns ErrNotFound for an absent torrent.
func (s *Session) Files(ctx context.Context, hash string) ([]File, error) {
	files, _, err := s.files(ctx, hash)
	return files, err
}

func (s *Session) files(ctx context.Context, hash string) ([]File, []int, error) {
	if !hashPattern.MatchString(hash) {
		return nil, nil, ErrConfig
	}
	var row filesRow
	params := []any{strings.ToLower(hash), []string{"files", "file_priorities"}}
	if _, err := s.client.call(ctx, s.cookie, "core.get_torrent_status", params, &row); err != nil {
		return nil, nil, err
	}
	// Deluge answers an unknown torrent with an empty status.
	if row.Files == nil {
		return nil, nil, ErrNotFound
	}
	files := make([]File, 0, len(*row.Files))
	for i, file := range *row.Files {
		if file.Index == nil || *file.Index != i || file.Path == "" || file.Size == nil || *file.Size < 0 {
			return nil, nil, ErrResponse
		}
		files = append(files, File{Index: i, Path: file.Path, Size: *file.Size})
	}
	return files, row.Priorities, nil
}

// SkipFiles gives the indexed files priority 0 and keeps the priority of
// every other file.
func (s *Session) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	files, priorities, err := s.files(ctx, hash)
	if err != nil || len(indexes) == 0 {
		return err
	}
	// Deluge silently ignores a list that does not cover every file.
	if len(priorities) != len(files) {
		return ErrResponse
	}
	for _, index := range indexes {
		if index < 0 || index >= len(priorities) {
			return ErrConfig
		}
		priorities[index] = 0
	}
	params := []any{[]string{strings.ToLower(hash)}, map[string]any{"file_priorities": priorities}}
	_, err = s.client.call(ctx, s.cookie, "core.set_torrent_options", params, nil)
	return err
}
