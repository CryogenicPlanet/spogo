//go:build unix

package spotify

import (
	"os"
	"strings"
	"syscall"
	"testing"
)

type mixBackupForeignOwnerInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (i mixBackupForeignOwnerInfo) Sys() any { return &i.stat }

func TestNativeMixBackupRejectsForeignOwner(t *testing.T) {
	info, err := os.Stat(mixPrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid ^= 1
	foreign := mixBackupForeignOwnerInfo{FileInfo: info, stat: stat}
	if err := validatePrivateMixBackupDirectory(foreign); err == nil || !strings.Contains(err.Error(), "owned by the current user") {
		t.Fatalf("accepted backup directory owned by a different user: %v", err)
	}
}
