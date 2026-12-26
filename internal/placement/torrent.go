package placement

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// TorrentFile restricts the WebAPI content path to this download's own
// directory. One finished movie video may be at the root or in a subfolder.
func (roots *Roots) TorrentFile(content, category, marker string) (string, error) {
	expected := filepath.Join(roots.downloadsPath, category, marker)
	if _, err := roots.DownloadDir(expected, category, marker); err != nil {
		return "", err
	}
	if !filepath.IsAbs(content) || filepath.Clean(content) != content || !within(expected, content) {
		return "", errors.New("torrent content path is outside its download directory")
	}
	relative, err := filepath.Rel(roots.downloadsPath, content)
	if err != nil {
		return "", err
	}
	return roots.videoUnder(relative)
}

// BlackholeEntry restricts a settled blackhole entry to the completed folder,
// which must be inside the download root, and to the Download's own name:
// the bare UUID (a file or folder) or a file whose stem is the UUID (DLD-030).
func (roots *Roots) BlackholeEntry(completed, content, marker string) (string, error) {
	if !component(marker) || !filepath.IsAbs(completed) || filepath.Clean(completed) != completed || !within(roots.downloadsPath, completed) {
		return "", errors.New("blackhole completed folder is outside the download root")
	}
	name := filepath.Base(content)
	if !filepath.IsAbs(content) || filepath.Clean(content) != content || filepath.Dir(content) != completed ||
		(name != marker && strings.TrimSuffix(name, filepath.Ext(name)) != marker) {
		return "", errors.New("blackhole entry is not this download's completed entry")
	}
	relative, err := filepath.Rel(roots.downloadsPath, content)
	if err != nil {
		return "", err
	}
	return roots.videoUnder(relative)
}

// videoUnder selects the single finished video at relative: the entry itself
// or the only video below it.
func (roots *Roots) videoUnder(relative string) (string, error) {
	parent, err := openDirectory(roots.downloads, filepath.Dir(relative), false)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	name := filepath.Base(relative)
	info, err := parent.Lstat(name)
	if err != nil {
		return "", err
	}
	if info.Mode().IsRegular() && videoPath(name) {
		return relative, nil
	}
	if !info.IsDir() {
		return "", errors.New("unsafe torrent content path")
	}
	dir, err := childDirectory(parent, name, false)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	var selected string
	err = fs.WalkDir(dir.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !videoPath(path) {
			return nil
		}
		if selected != "" || !entry.Type().IsRegular() {
			return errors.New("ambiguous or unsafe video payload")
		}
		selected = filepath.Join(relative, filepath.FromSlash(path))
		return nil
	})
	if err != nil {
		return "", err
	}
	if selected == "" {
		return "", errors.New("video payload not found")
	}
	return selected, nil
}

func videoPath(path string) bool {
	extension := strings.ToLower(filepath.Ext(path))
	return extension == ".mp4" || extension == ".mkv"
}

func verifyStagedHardlink(ctx context.Context, target *os.Root, stage string, reader *os.File, want Fingerprint) error {
	original, err := reader.Stat()
	if err != nil {
		return err
	}
	linked, err := target.Lstat(stage)
	if err != nil {
		return err
	}
	if !linked.Mode().IsRegular() || !os.SameFile(original, linked) {
		return errors.New("source changed while staging hardlink")
	}
	got, err := inspect(ctx, target, stage)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("source changed after import was planned")
	}
	return nil
}

// verifyStagedClone checks that a reflinked stage is a new file with the
// journaled content. Hashing the clone also detects a source replaced or
// changed since it was planned.
func verifyStagedClone(ctx context.Context, target *os.Root, stage string, original os.FileInfo, want Fingerprint) error {
	cloned, err := target.Lstat(stage)
	if err != nil {
		return err
	}
	if !cloned.Mode().IsRegular() || os.SameFile(original, cloned) {
		return errors.New("reflink did not create a new file")
	}
	got, err := inspect(ctx, target, stage)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("source changed after import was planned")
	}
	return nil
}
