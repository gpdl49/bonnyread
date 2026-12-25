//go:build !windows

package service

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// grantDataDir gives a system service account ownership of the data
// directory and everything in it. Without root it only checks that the
// account exists, so a package script that chowns the directory itself still
// works.
func grantDataDir(dir, account string) error {
	if account == "" {
		return nil
	}
	found, err := user.Lookup(account)
	if err != nil {
		return fmt.Errorf("service account %s does not exist; the package creates it (DEP-035): %w", account, err)
	}
	if os.Geteuid() != 0 {
		return nil
	}
	uid, err := strconv.Atoi(found.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(found.Gid)
	if err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(name, uid, gid)
	})
}

func grantAfterInstall(string, string) error { return nil }
