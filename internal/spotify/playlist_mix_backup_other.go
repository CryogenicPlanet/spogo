//go:build !unix

package spotify

import (
	"errors"
	"os"
)

func validatePrivateMixBackupDirectory(os.FileInfo) error {
	return errors.New("native Mix apply currently requires Unix private-directory ownership/permissions and durable directory sync; this platform is not supported")
}
