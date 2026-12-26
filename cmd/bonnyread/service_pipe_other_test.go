//go:build !windows

package main

import (
	"errors"
	"testing"
)

func currentUserSID(*testing.T) string { return "" }

func localEndpointGet(string, string) (int, string, error) {
	return 0, "", errors.New("named pipes exist only on Windows")
}
