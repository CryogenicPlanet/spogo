//go:build unix

package spotify

import (
	"errors"
	"os"
	"syscall"
)

func validatePrivateMixBackupDirectory(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ok || uint64(stat.Uid) != uint64(os.Geteuid()) {
		return errors.New("backup directory must be owned by the current user and have no group/other permissions (use mode 0700)")
	}
	return nil
}
