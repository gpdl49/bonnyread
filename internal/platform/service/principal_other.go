//go:build !windows

package service

import "errors"

// CurrentUserPrincipal is Windows-only; Unix installs name the user.
func CurrentUserPrincipal() (string, error) {
	return "", errors.New("--grant-pairing current-user is supported only on Windows; name the user instead")
}
