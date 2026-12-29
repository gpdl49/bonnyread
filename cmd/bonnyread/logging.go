package main

import (
	"log"
	"log/slog"
	"os"
	"slices"

	"github.com/mattn/go-isatty"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

func configureLogging(args []string) {
	output := os.Stderr
	if len(args) == 0 || slices.Equal(args, []string{"migrate", "up"}) || slices.Equal(args, []string{"service", "run"}) {
		output = os.Stdout
	}
	setLogOutput(output)
}

func setLogOutput(output *os.File) {
	// SetDefault also redirects the standard log package, including the
	// default net/http error logger used by listeners without an ErrorLog.
	slog.SetDefault(logging.New(output, isatty.IsTerminal(output.Fd()), nodeID(), nil))
}

func httpErrorLogger() *log.Logger {
	return slog.NewLogLogger(slog.Default().Handler(), slog.LevelError)
}
