package spotify

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// saveNativeMixBackup saves only the already validated playlist snapshot, never
// session/request/authentication data. The explicit directory must exist. A
// directory-bound exclusive open avoids clobbering older backups or following
// a raced file symlink. Both file and directory are synced before a POST is safe.
func saveNativeMixBackup(dir string, snapshot MixSnapshot) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return "", err
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer directory.Close()
	info, err := directory.Stat()
	if err != nil {
		return "", err
	}
	if err := validatePrivateMixBackupDirectory(info); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	name := "mix-before-" + time.Now().UTC().Format("20060102T150405.000000000Z") + "-" + hex.EncodeToString(nonce[:]) + ".json"
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	complete := false
	defer func() {
		_ = f.Close()
		if !complete {
			// This exact new file is ours and no network mutation has happened.
			_ = root.Remove(name)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return "", fmt.Errorf("set backup permissions: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("sync backup: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := directory.Sync(); err != nil {
		return "", fmt.Errorf("sync backup directory: %w", err)
	}
	complete = true
	return filepath.Join(abs, name), nil
}
