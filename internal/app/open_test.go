package app

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
)

// A setup failure closes the partly built App, which must neither panic nor
// replace the setup error.
func TestOpenReturnsSetupError(t *testing.T) {
	config := rootFolderTestConfig(t, false)
	config.DownloadDir = filepath.Join(config.DownloadDir, "missing")
	core, err := Open(t.Context(), config)
	if core != nil {
		_ = core.Close()
	}
	if core != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open returned app=%t, error=%v, want the missing download root", core != nil, err)
	}
}
