package housekeeping

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

type measuredTree struct {
	files     map[string]measuredFile
	size      int64
	newest    time.Time
	changedAt time.Time
	protected bool
}

type measuredFile struct {
	info    fs.FileInfo
	changed time.Time
}

func scanTree(path string) (measuredTree, error) {
	tree := measuredTree{files: map[string]measuredFile{}}
	var device uint64
	err := filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fileDevice, links, changed, err := orphanMetadata(name)
		if err != nil {
			return err
		}
		if name == path {
			device = fileDevice
		}
		tree.files[name] = measuredFile{info: info, changed: changed}
		tree.protected = tree.protected || fileDevice != device
		tree.newest = maxTime(tree.newest, info.ModTime())
		tree.changedAt = maxTime(tree.changedAt, changed)
		if info.Mode().IsRegular() {
			tree.size += info.Size()
			tree.protected = tree.protected || links != 1
		} else if !info.IsDir() {
			tree.protected = true
		}
		return nil
	})
	return tree, err
}

func (tree measuredTree) same(other measuredTree) bool {
	if len(tree.files) != len(other.files) {
		return false
	}
	for path, before := range tree.files {
		after, exists := other.files[path]
		if !exists || !os.SameFile(before.info, after.info) || before.info.Mode() != after.info.Mode() ||
			before.info.Size() != after.info.Size() || !before.info.ModTime().Equal(after.info.ModTime()) ||
			!before.changed.Equal(after.changed) {
			return false
		}
	}
	return true
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// symlinkClaims records the destination of each link without walking into it.
func symlinkClaims(ctx context.Context, roots []string) ([]string, error) {
	var claims []string
	for _, root := range roots {
		root = resolve(root)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if path == root && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.Type()&fs.ModeSymlink == 0 {
				return nil
			}
			to, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if !filepath.IsAbs(to) {
				to = filepath.Join(filepath.Dir(path), to)
			}
			claims = append(claims, filepath.Clean(to), resolve(to))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return claims, nil
}
