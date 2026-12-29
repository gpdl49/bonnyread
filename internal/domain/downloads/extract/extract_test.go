package extract_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwaples/rardecode/v2"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
)

const id = "0b8f6b2e-7d1c-4c55-9a43-1d1e5f1e9a01"

func writeZip(t *testing.T, path string, files map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func zipBytes(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inner.zip")
	writeZip(t, path, files)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func plenty(string) (uint64, error) { return 1 << 40, nil }

func request(payload, staging string) extract.Request {
	return extract.Request{
		ID: id, Payload: payload, Kind: extract.KindMovie,
		Staging: extract.Staging{Root: staging}, Limits: extract.DefaultLimits(extract.KindMovie), Free: plenty,
	}
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, path)
			out[rel] = string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRunExtractsIntoStagingAndLeavesThePayloadAlone(t *testing.T) {
	payload, staging := t.TempDir(), filepath.Join(t.TempDir(), extract.StagingDirName)
	writeZip(t, filepath.Join(payload, "movie.zip"), map[string][]byte{"Movie.2020.mkv": []byte("video")})
	writeZip(t, filepath.Join(payload, "Subs", "subs.zip"), map[string][]byte{"en.srt": []byte("subs")})
	if err := os.WriteFile(filepath.Join(payload, "movie.nfo"), []byte("nfo"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, payload)
	// A stale attempt must not survive.
	stale := extract.Staging{Root: staging}
	if err := os.MkdirAll(filepath.Join(stale.Partial(id), "junk"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stale.Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale.Dir(id), "old.mkv"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	var progressed bool
	req := request(payload, staging)
	req.Progress = func(written, total uint64) { progressed = progressed || written > 0 }
	result, err := extract.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dir != filepath.Join(staging, id) {
		t.Fatalf("dir = %q", result.Dir)
	}
	if want := []string{"Movie.2020.mkv", "Subs/en.srt"}; !slices.Equal(result.Files, want) {
		t.Fatalf("files = %v, want %v", result.Files, want)
	}
	if result.Bytes != uint64(len("video")+len("subs")) {
		t.Fatalf("bytes = %d", result.Bytes)
	}
	if _, err := os.Stat(stale.Partial(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial directory survived: %v", err)
	}
	if after := snapshot(t, payload); !mapsEqual(before, after) {
		t.Fatalf("payload changed: %v → %v", before, after)
	}
	if !progressed {
		t.Fatal("no progress was reported")
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestRunExtractsNestedArchivesWithinTheLimit(t *testing.T) {
	payload, staging := t.TempDir(), t.TempDir()
	inner := zipBytes(t, map[string][]byte{"Movie.mkv": []byte("video")})
	writeZip(t, filepath.Join(payload, "outer.zip"), map[string][]byte{"inner.zip": inner})
	result, err := extract.Run(context.Background(), request(payload, staging))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Files, []string{"Movie.mkv"}) {
		t.Fatalf("files = %v", result.Files)
	}

	req := request(payload, staging)
	two := zipBytes(t, map[string][]byte{"a.zip": inner, "b.zip": inner})
	writeZip(t, filepath.Join(payload, "outer.zip"), map[string][]byte{"two.zip": two})
	req.Limits.MaxNested = 2
	if _, err := extract.Run(context.Background(), req); extract.ReasonOf(err) != extract.ReasonLimitExceeded {
		t.Fatalf("three nested archives over a limit of two: %v", err)
	}
	if _, err := os.Stat(req.Staging.Partial(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial directory survived a failure: %v", err)
	}
}

func TestRunEnforcesByteAndRatioLimits(t *testing.T) {
	payload, staging := t.TempDir(), t.TempDir()
	writeZip(t, filepath.Join(payload, "big.zip"), map[string][]byte{"Movie.mkv": bytes.Repeat([]byte{0}, 1<<20)})
	req := request(payload, staging)
	req.Limits.MaxBytes = 1000
	if _, err := extract.Run(context.Background(), req); extract.ReasonOf(err) != extract.ReasonLimitExceeded {
		t.Fatalf("byte limit: %v", err)
	}
	req = request(payload, staging)
	req.Limits.MaxRatio = 5 // a megabyte of zeros compresses far beyond 5:1
	if _, err := extract.Run(context.Background(), req); extract.ReasonOf(err) != extract.ReasonLimitExceeded {
		t.Fatalf("ratio limit: %v", err)
	}
	if extract.ReasonLimitExceeded.Class() != extract.ClassPermanent || !extract.ReasonLimitExceeded.Blocklists() || extract.ReasonLimitExceeded.Searches() {
		t.Fatal("extract_limit_exceeded is permanent, blocklists and does not search")
	}
}

func TestRunChecksFreeSpaceBeforeExtracting(t *testing.T) {
	payload, staging := t.TempDir(), t.TempDir()
	writeZip(t, filepath.Join(payload, "movie.zip"), map[string][]byte{"Movie.mkv": bytes.Repeat([]byte("v"), 4096)})
	req := request(payload, staging)
	req.Limits.MaxRatio = 0 // repeated bytes compress far beyond 5:1
	req.Reserve = 100
	req.Free = func(string) (uint64, error) { return 4096 + 99, nil }
	_, err := extract.Run(context.Background(), req)
	if extract.ReasonOf(err) != extract.ReasonDiskFull || extract.ReasonDiskFull.Class() != extract.ClassTransient {
		t.Fatalf("need + reserve > free: %v", err)
	}
	req.Free = func(string) (uint64, error) { return 4096 + 100, nil }
	if _, err := extract.Run(context.Background(), req); err != nil {
		t.Fatalf("need + reserve = free: %v", err)
	}
}

func TestUncompressedSizeFallsBackToArchiveSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.tar")
	if err := os.WriteFile(path, make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := extract.UncompressedSize([]string{path}, nil); err != nil || got != 1100 {
		t.Fatalf("tar size = %d, %v; want 1100", got, err)
	}
	zipPath := filepath.Join(dir, "a.zip")
	writeZip(t, zipPath, map[string][]byte{"x": make([]byte, 5000)})
	if got, err := extract.UncompressedSize([]string{zipPath}, nil); err != nil || got != 5000 {
		t.Fatalf("zip size = %d, %v; want 5000", got, err)
	}
}

func TestRunExtractsMultiVolumeRAR(t *testing.T) {
	payload, staging := t.TempDir(), t.TempDir()
	copyTestdata(t, payload, "multivol.part1.rar", "multivol.part2.rar", "multivol.part3.rar", "multivol.part4.rar")
	if archives := extract.Find(payload, extract.KindMovie); len(archives) != 1 || !strings.HasSuffix(archives[0], "part1.rar") {
		t.Fatalf("archives = %v, want only the first volume", archives)
	}
	req := request(payload, staging)
	req.Limits.MaxRatio = 0
	result, err := extract.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Files) == 0 {
		t.Fatal("no files extracted")
	}

	// A missing volume is a corrupt payload (DLD-073).
	missing := t.TempDir()
	copyTestdata(t, missing, "multivol.part1.rar", "multivol.part2.rar", "multivol.part4.rar")
	req = request(missing, staging)
	req.Limits.MaxRatio = 0
	if _, err := extract.Run(context.Background(), req); extract.ReasonOf(err) != extract.ReasonCorrupt {
		t.Fatalf("missing volume: %v", err)
	}
}

func copyTestdata(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		src, err := os.Open(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(dst, src); err != nil {
			t.Fatal(err)
		}
		_ = src.Close()
		_ = dst.Close()
	}
}

func TestRunClassifiesCorruptAndMissingArchives(t *testing.T) {
	payload, staging := t.TempDir(), t.TempDir()
	writeZip(t, filepath.Join(payload, "movie.zip"), map[string][]byte{"Movie.mkv": bytes.Repeat([]byte("abc"), 10000)})
	data, err := os.ReadFile(filepath.Join(payload, "movie.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payload, "movie.zip"), data[:len(data)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = extract.Run(context.Background(), request(payload, staging))
	if reason := extract.ReasonOf(err); reason != extract.ReasonCorrupt && reason != extract.ReasonUnsupported {
		t.Fatalf("truncated zip: %v", err)
	}

	empty := t.TempDir()
	if _, err := extract.Run(context.Background(), request(empty, staging)); extract.ReasonOf(err) != extract.ReasonUnsupported {
		t.Fatalf("no archives: %v", err)
	}
}

func TestPasswordErrorsNeedTheUser(t *testing.T) {
	// The password path is exercised through the error classifier: no
	// encrypted fixture can be created without a RAR or 7-Zip encoder.
	err := extract.Classify(rardecode.ErrBadPassword)
	if extract.ReasonOf(err) != extract.ReasonPasswordRequired || extract.ReasonPasswordRequired.Class() != extract.ClassNeedsUser {
		t.Fatalf("bad password: %v", err)
	}
	if extract.ReasonOf(extract.Classify(rardecode.ErrArchivedFileEncrypted)) != extract.ReasonPasswordRequired {
		t.Fatal("encrypted files need a password")
	}
}

func TestNeededFollowsModeAndClientUnpacking(t *testing.T) {
	archives := []string{"a.rar"}
	cases := []struct {
		mode    extract.Mode
		unpacks bool
		want    bool
	}{
		{extract.ModeAuto, false, true},
		{extract.ModeAuto, true, false},
		{extract.ModeAlways, true, true},
		{extract.ModeNever, false, false},
	}
	for _, c := range cases {
		if got := extract.Needed(c.mode, c.unpacks, archives); got != c.want {
			t.Errorf("Needed(%s, %v) = %v", c.mode, c.unpacks, got)
		}
	}
	if extract.Needed(extract.ModeAlways, false, nil) {
		t.Error("no archives never need extraction")
	}
}

func TestFindSkipsMediaContainers(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"disc.iso", "book.cbz", "a.zip"} {
		writeZip(t, filepath.Join(dir, name), map[string][]byte{"x": []byte("x")})
	}
	base := func(paths []string) []string {
		var out []string
		for _, p := range paths {
			out = append(out, filepath.Base(p))
		}
		return out
	}
	if got := base(extract.Find(dir, extract.KindMovie)); slices.Contains(got, "disc.iso") || !slices.Contains(got, "a.zip") {
		t.Fatalf("movie archives = %v", got)
	}
	if got := base(extract.Find(dir, extract.KindComic)); slices.Contains(got, "book.cbz") {
		t.Fatalf("comic archives = %v", got)
	}
}

func TestPasswordsOrder(t *testing.T) {
	got := extract.Passwords("idx", []string{"g1", "", "idx", "g2"}, "Movie.2020.1080p{{secret}}")
	if want := []string{"idx", "g1", "g2", "secret"}; !slices.Equal(got, want) {
		t.Fatalf("passwords = %v, want %v", got, want)
	}
}

func TestStagingRejectsUnsafeIDs(t *testing.T) {
	staging := extract.Staging{Root: t.TempDir()}
	for _, bad := range []string{"", ".", "..", "a/b", "../x"} {
		if _, err := staging.Prepare(bad); err == nil {
			t.Errorf("Prepare(%q) succeeded", bad)
		}
	}
	if _, err := staging.Prepare(id); err != nil {
		t.Fatal(err)
	}
	ids, err := staging.Entries()
	if err != nil || !slices.Equal(ids, []string{id}) {
		t.Fatalf("entries = %v, %v", ids, err)
	}
}
