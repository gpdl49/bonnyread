package downloads

import "github.com/gpdl49/bonnyread/internal/platform/store/ent"

type DownloadView struct {
	Row          *ent.Download
	Torrent      map[string]any
	PolicyClocks []map[string]any
}
