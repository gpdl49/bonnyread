package main

import (
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"slices"

	"github.com/mattn/go-isatty"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

func isServiceRun(args []string) bool {
	return slices.Equal(args, []string{"service", "run"})
}

func configureLogging(args []string) (func(), error) {
	output := os.Stderr
	if len(args) == 0 || slices.Equal(args, []string{"migrate", "up"}) || isServiceRun(args) {
		output = os.Stdout
	}
	text := isatty.IsTerminal(output.Fd()) || isatty.IsCygwinTerminal(output.Fd())
	// Install the redactor before reporting startup configuration failures.
	slog.SetDefault(logging.New(output, text, nodeID(), nil))

	get := func(name string) (string, error) {
		setting, err := readBootstrap(name, os.LookupEnv)
		return setting.value, err
	}
	levelName, err := get("BONNYREAD_LOG_LEVEL")
	if err != nil {
		return nil, err
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(levelName)); err != nil {
		return nil, errors.New("invalid BONNYREAD_LOG_LEVEL")
	}
	format, err := get("BONNYREAD_LOG_FORMAT")
	if err != nil {
		return nil, err
	}
	if format != "" {
		text = format == "text"
	}
	path, err := get("BONNYREAD_LOG_FILE")
	if err != nil {
		return nil, err
	}
	writer := io.Writer(output)
	closeFile := func() {}
	if path != "" {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			return nil, errors.New("could not open BONNYREAD_LOG_FILE")
		}
		writer = io.MultiWriter(output, file)
		closeFile = func() { _ = file.Close() }
	}
	// SetDefault also redirects the standard log package.
	slog.SetDefault(logging.New(writer, text, nodeID(), &slog.HandlerOptions{Level: level}))
	return closeFile, nil
}

func httpErrorLogger() *log.Logger {
	return slog.NewLogLogger(slog.Default().Handler(), slog.LevelError)
}
