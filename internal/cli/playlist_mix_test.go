package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steipete/spogo/internal/spotify"
)

func TestMixSetFailsClosedBeforeClient(t *testing.T) {
	if err := (&PlaylistMixSetCmd{}).Run(nil); err != spotify.ErrNativeMixUnsupported {
		t.Fatalf("got %v", err)
	}
}

func TestNativeMixApplyRequiresBackupBeforeClient(t *testing.T) {
	cmd := PlaylistMixNativeCmd{Apply: true}
	if err := cmd.Run(nil); err == nil || !strings.Contains(err.Error(), "--backup-dir") {
		t.Fatalf("missing backup directory did not fail before client initialization: %v", err)
	}
}

func TestNativeFadeExplicitTiming(t *testing.T) {
	cmd := PlaylistMixNativeCmd{Preset: "fade", StartA: "570040ms", StartB: "0s", Duration: "8s"}
	a, b, d, err := cmd.fadeTiming()
	if err != nil || a != 570040 || b != 0 || d != 8000 {
		t.Fatalf("timing %d/%d/%d %v", a, b, d, err)
	}
	for _, change := range []func(*PlaylistMixNativeCmd){
		func(c *PlaylistMixNativeCmd) { c.StartA = "" }, func(c *PlaylistMixNativeCmd) { c.StartB = "" }, func(c *PlaylistMixNativeCmd) { c.Duration = "" },
		func(c *PlaylistMixNativeCmd) { c.StartA = "-1s" }, func(c *PlaylistMixNativeCmd) { c.Duration = "1ns" }, func(c *PlaylistMixNativeCmd) { c.Preset = "none" },
	} {
		c := cmd
		change(&c)
		if _, _, _, err := c.fadeTiming(); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
}

func TestRestoreSnapshotStrictIdentity(t *testing.T) {
	const id = "1111111111111111111111"
	snapshot := spotify.MixSnapshot{PlaylistURI: "spotify:playlist:" + id, Name: "Mix Lab — CLI Test — Example", OrderFingerprint: "fingerprint", Items: []spotify.MixOccurrence{{UID: "a", RecipeBase64: "recipe"}, {UID: "b"}}}
	file := filepath.Join(t.TempDir(), "snapshot.json")
	write := func(s spotify.MixSnapshot, tail string) {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(b, []byte(tail)...), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(snapshot, "")
	cmd := PlaylistMixNativeCmd{Playlist: id, ExpectName: snapshot.Name, ExpectedOrder: snapshot.OrderFingerprint, Preset: "restore", RecipeSnapshot: file, FromUID: "a", ToUID: "b"}
	if r, err := cmd.restoreRecipe(id); err != nil || r != "recipe" {
		t.Fatalf("restore %q %v", r, err)
	}
	for _, change := range []func(*PlaylistMixNativeCmd){func(c *PlaylistMixNativeCmd) { c.ExpectName = "other" }, func(c *PlaylistMixNativeCmd) { c.ExpectedOrder = "other" }, func(c *PlaylistMixNativeCmd) { c.FromUID = "b" }, func(c *PlaylistMixNativeCmd) { c.Preset = "none" }, func(c *PlaylistMixNativeCmd) { c.RecipeSnapshot = "" }} {
		c := cmd
		change(&c)
		if _, err := c.restoreRecipe(id); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
	write(snapshot, "{}")
	if _, err := cmd.restoreRecipe(id); err == nil {
		t.Fatal("accepted trailing JSON")
	}
}
