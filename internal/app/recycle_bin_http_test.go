package app

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A path through a symbolic link, such as macOS's /var, is the caller's
// mistake, so the API must refuse it as one.
func TestRecycleBinHTTPRefusesLinkedPath(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	dir := t.TempDir()
	bin, link := filepath.Join(dir, "bin"), filepath.Join(dir, "link")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	h.expect(h.send("PUT", "/api/v1/recycle-bin", fmt.Sprintf(`{"path":%q,"retentionDays":7,"roots":[]}`, link), owner), 422, "invalid_recycle_bin")
}
