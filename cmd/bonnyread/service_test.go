package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestServiceCommandUsage(t *testing.T) {
	ctx := context.Background()
	for _, args := range [][]string{
		{},
		{"reinstall"},
		{"run", "extra"},
		{"status", "extra"},
		{"start", "--data", "/srv/bonnyread"},
		{"install", "--unknown"},
	} {
		if err := runServiceCommand(ctx, args, io.Discard); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("service %v: err = %v, want usage", args, err)
		}
	}
	for args, want := range map[string]string{
		"install --scope session":             "unknown service scope",
		"install --data relative":             "absolute path",
		"install --env lower=1":               "upper-case key",
		"status --scope session":              "unknown service scope",
		"install --env BONNYREAD_DATA_DIR=/x": "cannot set",
	} {
		err := runServiceCommand(ctx, strings.Fields(args), io.Discard)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("service %s: err = %v, want %q", args, err, want)
		}
	}
}
