package engine

import (
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
)

const publicCoverage = "../testdata/prowlarr/public-fixtures.tsv"

// TestPinnedPublicFixtures uses the verified tree fetched by the golden
// check. It never makes a tracker request.
func TestPinnedPublicFixtures(t *testing.T) {
	dir := os.Getenv("BONNYREAD_CARDIGANN_VERIFIED_DIR")
	if dir == "" {
		t.Skip("run scripts/check-cardigann-golden for the pinned feed")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no pinned definitions: %v", err)
	}
	table, err := os.ReadFile(publicCoverage)
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for line := range strings.Lines(strings.TrimSpace(string(table))) {
		id, reason, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || id == "" || reason == "" || status[id] != "" {
			t.Fatalf("invalid fixture table row %q", line)
		}
		if id != "definition" || reason != "fixture status" {
			status[id] = reason
		}
	}
	recorded, missing := 0, 0
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(path)
		if feed.Validate(name, body).Meta.Type != "public" {
			continue
		}
		def, err := Parse(name, body)
		if err != nil || def.UnsupportedReason() != "" {
			continue
		}
		_, err = os.Stat(filepath.Join(filepath.Dir(publicCoverage), "recorded", name+".json"))
		switch reason := status[def.ID]; {
		case reason == "":
			t.Errorf("%s has no fixture status (recorded=%v)", def.ID, err == nil)
		case reason == "recorded fixture" && err == nil:
			recorded++
		case reason != "recorded fixture" && os.IsNotExist(err):
			missing++
		default:
			t.Errorf("%s fixture status %q disagrees with the recording directory: %v", def.ID, reason, err)
		}
		delete(status, def.ID)
	}
	for id := range status {
		t.Errorf("fixture table lists %s, which is outside the supported public catalogue", id)
	}
	t.Logf("%d supported public definitions have a recorded fixture, %d lack one", recorded, missing)
}

// TestPinnedSeparateSearchAddresses verifies OPN-142 using the feed's
// definitions and the general search request check, without network I/O.
func TestPinnedSeparateSearchAddresses(t *testing.T) {
	dir := os.Getenv("BONNYREAD_CARDIGANN_VERIFIED_DIR")
	if dir == "" {
		t.Skip("run scripts/check-cardigann-golden for the pinned feed")
	}
	for _, name := range []string{"thepiratebay.yml", "yts.yml"} {
		t.Run(name, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			_, reason := Inspect(name, body)
			if reason != separateSearchAddress {
				t.Errorf("support reason %q, want %q", reason, separateSearchAddress)
			}
		})
	}
}

// The build and image take their application inputs from the checkout. Keep
// the verified feed outside those inputs, even under a different file name.
func TestPinnedDefinitionsAreNotBuildInputs(t *testing.T) {
	dir := os.Getenv("BONNYREAD_CARDIGANN_VERIFIED_DIR")
	if dir == "" {
		t.Skip("run scripts/check-cardigann-golden for the pinned feed")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no pinned definitions: %v", err)
	}
	definitions := make(map[[32]byte]string, len(files))
	lengths := make(map[int64]bool)
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		definitions[sha256.Sum256(body)] = filepath.Base(path)
		lengths[int64(len(body))] = true
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "ls-files", "-z")
	cmd.Dir = strings.TrimSpace(string(root))
	tracked, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for file := range strings.SplitSeq(strings.TrimSuffix(string(tracked), "\x00"), "\x00") {
		path := filepath.Join(cmd.Dir, file)
		stat, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !stat.Mode().IsRegular() || !lengths[stat.Size()] {
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if name := definitions[sha256.Sum256(body)]; name != "" {
			t.Errorf("build source %s contains pinned feed definition %s", file, name)
		}
	}
}
