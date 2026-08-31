package spotify

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNativeMixBackupIsUniquePrivateAndSnapshotCompatible(t *testing.T) {
	requireNativeMixBackupSupport(t)
	dir := mixPrivateTempDir(t)
	want := mixTestSnapshot()
	want.Items[0].RecipeBase64 = b64(nativeNoTransitionRecipe(want.Items[0], want.Items[1]))
	first, err := saveNativeMixBackup(dir, want)
	if err != nil {
		t.Fatal(err)
	}
	second, err := saveNativeMixBackup(dir, want)
	if err != nil || first == second {
		t.Fatalf("backup was not exclusively unique: %q %q %v", first, second, err)
	}
	for _, path := range []string{first, second} {
		if !filepath.IsAbs(path) || filepath.Dir(path) != dir || !strings.HasPrefix(filepath.Base(path), "mix-before-") || !strings.HasSuffix(path, ".json") {
			t.Fatalf("unexpected backup path %q", path)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
			t.Fatalf("backup file is not a private regular file: %v %v", info, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got MixSnapshot
		if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("snapshot changed during backup: %+v %v", got, err)
		}
		if strings.Contains(string(data), "access_token") || strings.Contains(string(data), "Authorization") {
			t.Fatal("backup unexpectedly contains request/session material")
		}
	}
}

func TestNativeMixBackupSerializationFailureCreatesNothing(t *testing.T) {
	requireNativeMixBackupSupport(t)
	dir := mixPrivateTempDir(t)
	snapshot := mixTestSnapshot()
	snapshot.MixMetadata = map[string]any{"unserializable": math.NaN()}
	if path, err := saveNativeMixBackup(dir, snapshot); err == nil || path != "" {
		t.Fatalf("invalid backup accepted: %q %v", path, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("serialization failure left an artifact: %v %v", entries, err)
	}
}

func TestNativeMixBackupRejectsSharedDirectory(t *testing.T) {
	requireNativeMixBackupSupport(t)
	dir := mixPrivateTempDir(t)
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if path, err := saveNativeMixBackup(dir, mixTestSnapshot()); err == nil || path != "" || !strings.Contains(err.Error(), "no group/other permissions") {
		t.Fatalf("shared directory accepted: %q %v", path, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("shared directory rejection left a file: %v %v", entries, err)
	}
}

func requireNativeMixBackupSupport(t *testing.T) {
	t.Helper()
	info, err := os.Stat(mixPrivateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePrivateMixBackupDirectory(info); err != nil {
		if strings.Contains(err.Error(), "this platform is not supported") {
			t.Skip("native Mix apply backup guarantees are Unix-only")
		}
		t.Fatal(err)
	}
}

func mixPrivateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// testing.TempDir may create a 0755 leaf within its private parent. The
	// explicit backup contract validates the selected directory itself.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
