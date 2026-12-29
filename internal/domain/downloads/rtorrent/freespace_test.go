package rtorrent_test

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent/rtorrenttest"
)

func TestFreeSpace(t *testing.T) {
	fake := rtorrenttest.New("/srv/downloads")
	defer fake.Close()
	c, err := rtorrent.New(fake.Endpoint(), rtorrenttest.Username, rtorrenttest.Secret)
	if err != nil {
		t.Fatal(err)
	}
	root := "/srv/dl+media@x~1:%/bonnyread"
	if _, _, err := c.FreeSpace(t.Context(), root); !errors.Is(err, rtorrent.ErrNotFound) {
		t.Fatalf("empty daemon: %v", err)
	}
	fake.Set("0123456789abcdef0123456789abcdef01234567", rtorrenttest.Torrent{"d.directory_base": "/srv/other/x"})
	if _, _, err := c.FreeSpace(t.Context(), root); !errors.Is(err, rtorrent.ErrNotFound) {
		t.Fatalf("unmanaged torrent: %v", err)
	}
	fake.Set("1123456789abcdef0123456789abcdef01234567", rtorrenttest.Torrent{"d.directory_base": root + "/attempt", "d.free_diskspace": int64(42)})
	dir, free, err := c.FreeSpace(t.Context(), root)
	if err != nil || dir != root+"/attempt" || free != 42 {
		t.Fatalf("managed torrent: %q %d %v", dir, free, err)
	}
	for _, bad := range []string{"relative", "/a b", "/x/../y"} {
		if _, _, err := c.FreeSpace(t.Context(), bad); !errors.Is(err, rtorrent.ErrConfig) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
