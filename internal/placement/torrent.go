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

// stageHardlink pins both directories. A successful link gives the caller
// exclusive ownership of the stage name, including during verification.
func stageHardlink(source, target *os.Root, name, stage string) (bool, error) {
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
	return true, nil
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
