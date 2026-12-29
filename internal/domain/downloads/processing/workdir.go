package processing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Source is a payload file to hold.
type Source struct {
	// Path is the file's absolute path in the client's payload.
	Path string
	// Rel is its path inside the working directory.
	Rel   string
	Class string
}

// Populate copies each source into the working directory by reflink,
// falling back to a full copy, and never hardlinks: the external tool may
// rewrite the file, and the client's copy must stay untouched (DLD-077). It
// returns the held files, all pending.
func Populate(ctx context.Context, workdir string, sources []Source) ([]File, error) {
	if err := os.MkdirAll(workdir, 0o750); err != nil {
		return nil, err
	}
	var files []File
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !validRelative(filepath.ToSlash(source.Rel)) {
			return nil, fmt.Errorf("invalid working path %q", source.Rel)
		}
		target := filepath.Join(workdir, source.Rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return nil, err
		}
		size, err := cloneOrCopy(ctx, source.Path, target)
		if err != nil {
			return nil, err
		}
		files = append(files, File{Path: filepath.ToSlash(source.Rel), Size: size, Class: source.Class, Result: Pending})
	}
	return files, nil
}

// Inventory lists the regular files already in a working directory, such as
// extraction output, with classify naming each file's class. Only files of
// class media are held unless media is empty, in which case every file is.
func Inventory(workdir string, classify func(string) string) ([]File, error) {
	var files []File
	err := filepath.WalkDir(workdir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(workdir, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		files = append(files, File{Path: rel, Size: info.Size(), Class: classify(rel), Result: Pending})
		return nil
	})
	if err != nil {
		return nil, err
	}
	media := slices.DeleteFunc(slices.Clone(files), func(f File) bool { return f.Class != "media" })
	if len(media) > 0 {
		return media, nil
	}
	return files, nil
}

func cloneOrCopy(ctx context.Context, from, to string) (int64, error) {
	src, err := os.Open(from)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("%s is not a regular file", from)
	}
	_ = os.Remove(to)
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return 0, err
	}
	if reflink(dst, src) == nil {
		return info.Size(), dst.Close()
	}
	n, err := io.Copy(dst, readerCtx{ctx, src})
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(to)
		return 0, err
	}
	if n != info.Size() {
		_ = os.Remove(to)
		return 0, errors.New("source changed while it was copied")
	}
	return n, nil
}

type readerCtx struct {
	ctx context.Context
	r   io.Reader
}

func (r readerCtx) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
