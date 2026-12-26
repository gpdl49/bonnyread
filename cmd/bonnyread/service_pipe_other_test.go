//go:build !windows

package main

import "errors"

func localEndpointGet(string, string) (int, string, error) {
	return 0, "", errors.New("named pipes exist only on Windows")
}
