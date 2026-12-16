package placement

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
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

// stageHardlink pins both directories and checks the result against the open
// source. A renamed or replaced source cannot be published as this effect.
func stageHardlink(ctx context.Context, source, target *os.Root, name, stage string, reader *os.File, want Fingerprint) (bool, error) {
	from, err := source.Open(".")
	if err != nil {
		return false, err
	}
	defer from.Close()
	to, err := target.Open(".")
	if err != nil {
		return false, err
	}
	defer to.Close()
	err = unix.Linkat(int(from.Fd()), name, int(to.Fd()), stage, 0)
	if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EPERM) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	original, err := reader.Stat()
	if err != nil {
		return false, err
	}
	linked, err := target.Lstat(stage)
	if err != nil {
		return false, err
	}
	if !linked.Mode().IsRegular() || !os.SameFile(original, linked) {
		return false, errors.Join(errors.New("source changed while staging hardlink"), target.Remove(stage))
	}
	got, err := inspect(ctx, target, stage)
	if err != nil {
		return false, err
	}
	if got != want {
		return false, errors.New("source changed after import was planned")
	}
	return true, nil
}
