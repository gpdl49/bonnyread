package app

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
)

// terminal download phases (EVL-061); every other phase is InFlight.
var terminalPhases = downloadrow.DownloadTerminalPhases
