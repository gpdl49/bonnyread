package main

import (
	"errors"
	"io"
	"log/slog"
	"os"

	"github.com/mattn/go-isatty"
)

func configureLogging(cfg bootstrapConfig) (func(), error) {
	previous := slog.Default()
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.value("BONNYREAD_LOG_LEVEL"))); err != nil {
		return nil, errors.New("invalid BONNYREAD_LOG_LEVEL")
	}
	options := &slog.HandlerOptions{Level: level}
	format := cfg.value("BONNYREAD_LOG_FORMAT")
	if format == "" {
		format = "json"
		if isatty.IsTerminal(os.Stdout.Fd()) || isatty.IsCygwinTerminal(os.Stdout.Fd()) {
			format = "text"
		}
	}
	writer := io.Writer(os.Stdout)
	var file *os.File
	if path := cfg.value("BONNYREAD_LOG_FILE"); path != "" {
		var err error
		file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			return nil, errors.New("could not open BONNYREAD_LOG_FILE")
		}
		writer = io.MultiWriter(writer, file)
	}
	var handler slog.Handler
	if format == "text" {
		handler = slog.NewTextHandler(writer, options)
	} else {
		handler = slog.NewJSONHandler(writer, options)
	}
	slog.SetDefault(slog.New(handler))
	return func() {
		slog.SetDefault(previous)
		if file != nil {
			_ = file.Close()
		}
	}, nil
}
