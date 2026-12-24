package blackhole

import (
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	DefaultSettle = 60 * time.Second
	maxEntries    = 65536
	maxDepth      = 64
)

// Observation is caller-owned policy state. Pass the returned value (including
// the cleared value after absence or error) into the next poll. Entry is relative
// to the completed root. Ready is evidence at poll time; import must revalidate.
type Observation struct {
	Entry       string
	Bytes       int64
	StableSince time.Time
	Ready       bool

	since time.Time
	last  time.Time
	root  fs.FileInfo
	nodes map[string]fs.FileInfo
}

// Observe accepts a bare UUID directory or file, or a single file whose stem
// is exactly the UUID. Two matching entries make the observation ambiguous.
func Observe(root *os.Root, id uuid.UUID, now time.Time, settle time.Duration, previous Observation) (Observation, error) {
	if !platformSupported {
		return Observation{}, ErrUnsupportedPlatform
	}
	cleared := Observation{last: previous.last}
	if now.IsZero() {
		return cleared, errors.New("invalid blackhole observation time")
	}
	now = now.UTC()
	if now.After(cleared.last) {
		cleared.last = now
	}
	if root == nil || id == uuid.Nil || settle < 0 {
		return cleared, errors.New("invalid blackhole observation parameters")
	}
	if settle == 0 {
		settle = DefaultSettle
	}
	// Reject samples behind the last accepted clock reading. Keep the
	// high-water mark while clearing the stability interval.
	if now.Before(previous.last) {
		return cleared, nil
	}
	current, err := scanStable(root, id)
	if err != nil || current.Entry == "" {
		return cleared, err
	}
	current.since = now
	if current.Bytes > 0 && current.sameTree(previous) {
		current.since = previous.since
	}
	current.StableSince = current.since
	current.last = now
	current.Ready = current.Bytes > 0 && now.Sub(current.StableSince) >= settle
	return current, nil
}

func scanStable(root *os.Root, id uuid.UUID) (Observation, error) {
	current, err := scan(root, id.String())
	if err != nil || current.Entry == "" {
		return Observation{}, err
	}
	check, err := scan(root, id.String())
	if err != nil {
		return Observation{}, err
	}
	if !current.sameTree(check) {
		return Observation{}, errors.New("completed tree changed during observation")
	}
	return current, nil
}

func (o Observation) sameTree(other Observation) bool {
	if o.Entry != other.Entry || !os.SameFile(o.root, other.root) || len(o.nodes) != len(other.nodes) {
		return false
	}
	for path, info := range o.nodes {
		if !sameNode(info, other.nodes[path]) {
			return false
		}
	}
	return true
}

func sameNode(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && changeTime(a) == changeTime(b)
}

func scan(root *os.Root, id string) (Observation, error) {
	dir, err := root.Stat(".")
	if err != nil {
		return Observation{}, err
	}
	o := Observation{root: dir, nodes: make(map[string]fs.FileInfo)}
	budget := maxEntries
	names, err := readNames(root, &budget)
	if err != nil {
		return Observation{}, err
	}
	for _, name := range names {
		if name != id && strings.TrimSuffix(name, filepath.Ext(name)) != id {
			continue
		}
		if o.Entry != "" {
			return Observation{}, errors.New("ambiguous completed UUID")
		}
		o.Entry = name
		if err := o.inspect(root, name, name, 0, &budget); err != nil {
			return Observation{}, err
		}
		if name != id && !o.nodes[name].Mode().IsRegular() {
			return Observation{}, errors.New("completed directory must be named with the exact UUID")
		}
	}
	after, err := root.Stat(".")
	if err != nil || !sameNode(dir, after) {
		return Observation{}, errors.New("completed folder changed during scan")
	}
	return o, nil
}

func readNames(dir *os.Root, budget *int) ([]string, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(*budget + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	*budget -= len(names)
	if *budget < 0 {
		return nil, errors.New("completed folder exceeds entry limit")
	}
	return names, nil
}

func (o *Observation) inspect(parent *os.Root, name, path string, depth int, budget *int) error {
	info, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	o.nodes[path] = info
	switch {
	case info.Mode().IsRegular():
		if info.Size() < 0 || info.Size() > math.MaxInt64-o.Bytes {
			return errors.New("invalid completed size")
		}
		o.Bytes += info.Size()
		return nil
	case !info.IsDir():
		return errors.New("unsupported completed entry type")
	case depth >= maxDepth:
		return errors.New("completed tree exceeds depth limit")
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer dir.Close()
	pinned, err := dir.Stat(".")
	if err != nil || !sameNode(info, pinned) {
		return errors.New("completed directory replaced")
	}
	names, err := readNames(dir, budget)
	if err != nil {
		return err
	}
	for _, child := range names {
		if err := o.inspect(dir, child, filepath.Join(path, child), depth+1, budget); err != nil {
			return err
		}
	}
	after, err := parent.Lstat(name)
	if err != nil || !sameNode(info, after) {
		return errors.New("completed directory changed")
	}
	return nil
}
