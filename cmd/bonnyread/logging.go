package main

import (
	"log"
	"log/slog"
	"os"

	"github.com/mattn/go-isatty"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

func configureLogging() {
	// SetDefault also redirects the standard log package, including the
	// default net/http error logger used by listeners without an ErrorLog.
	slog.SetDefault(logging.New(os.Stdout, isatty.IsTerminal(os.Stdout.Fd()), nodeID(), nil))
}

func httpErrorLogger() *log.Logger {
	return slog.NewLogLogger(slog.Default().Handler(), slog.LevelError)
}
