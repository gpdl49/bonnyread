//go:build windows

package service

import (
	"fmt"
	"os/exec"
)

func grantDataDir(string, string) error { return nil }

// grantAfterInstall gives the service's virtual account modify rights on the
// data directory, inherited by everything below it. The account exists only
// once the service is registered.
func grantAfterInstall(dir, account string) error {
	if account == "" {
		return nil
	}
	out, err := exec.Command("icacls", dir, "/grant", account+":(OI)(CI)M", "/T", "/Q").CombinedOutput()
	if err != nil {
		return fmt.Errorf("icacls: %w: %s", err, out)
	}
	return nil
}
