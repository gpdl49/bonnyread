// Package bundled exposes the profile database snapshot a release build may
// embed (07-profiles PRF-015, OPN-062). See snapshot/README.md.
package bundled

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
)

//go:embed all:snapshot
var embedded embed.FS

// Snapshot is a bundled database tree with its schema dependency.
type Snapshot struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Commit     string `json:"commit"`
	SchemaURL  string `json:"schemaUrl"`
	SchemaTag  string `json:"schemaTag"`
	// SchemaCommit is the commit the schema tag named when bundled.
	SchemaCommit string `json:"schemaCommit"`

	Database map[string][]byte `json:"-"`
	Schema   map[string][]byte `json:"-"`
}

// Load reads the embedded snapshot. ok is false when the build carries none.
func Load() (*Snapshot, bool, error) { return Read(embedded, "snapshot") }

// Read reads a snapshot laid out as snapshot/README.md describes from dir
// in fsys.
func Read(fsys fs.FS, dir string) (*Snapshot, bool, error) {
	raw, err := fs.ReadFile(fsys, path.Join(dir, "snapshot.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, false, fmt.Errorf("bundled snapshot.json: %w", err)
	}
	if s.Repository == "" || s.Branch == "" || s.Commit == "" || s.SchemaTag == "" {
		return nil, false, errors.New("bundled snapshot.json lacks the repository, branch, commit or schema tag")
	}
	if s.Database, err = tree(fsys, path.Join(dir, "database")); err != nil {
		return nil, false, err
	}
	if s.Schema, err = tree(fsys, path.Join(dir, "schema")); err != nil {
		return nil, false, err
	}
	return &s, true, nil
}

func tree(fsys fs.FS, root string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := p[len(root)+1:]
		if !pcd.IsPCDPath(rel) {
			return nil
		}
		content, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		files[rel] = content
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("bundled %s: %w", root, err)
	}
	if _, ok := files["pcd.json"]; !ok {
		return nil, fmt.Errorf("bundled %s has no pcd.json", root)
	}
	return files, nil
}
