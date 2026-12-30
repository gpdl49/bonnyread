package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
)

var _ downloader = downloads.TorrentDownloadClient{}
