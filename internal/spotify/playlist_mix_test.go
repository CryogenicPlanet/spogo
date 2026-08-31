package spotify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Synthetic local fixtures, never a real user's private playlist/row IDs.
const mixLabPlaylistID = "1111111111111111111111"
const mixLabPlaylistName = "Mix Lab — CLI Test — Example"

func mixTestItems() []MixOccurrence {
	return []MixOccurrence{
		{Position: 1, UID: "0123456789abcdef", URI: "spotify:track:6CGMZijOAZvTXG21T8t6R0", Name: "Innerbloom", DurationMS: 578040},
		{Position: 2, UID: "fedcba9876543210", URI: "spotify:track:2ouFrmMwYik8nQX2n9SeZu", Name: "On My Knees", DurationMS: 261001},
	}
}

func mixTestSnapshot() MixSnapshot {
	s := MixSnapshot{PlaylistURI: "spotify:playlist:" + mixLabPlaylistID, Name: mixLabPlaylistName, NativeRevision: "base-rev", MixRevision: "mix-rev", NativeMixState: "mixed", Items: mixTestItems()}
	s.OrderFingerprint = mixOrderFingerprint(s.PlaylistURI, s.Items)
	return s
}

func TestMixPlanStrictAdjacencyAndDuration(t *testing.T) {
	s := mixTestSnapshot()
	intent := MixIntent{FromUID: s.Items[0].UID, ToUID: s.Items[1].UID, ExpectedOrder: s.OrderFingerprint, Preset: "fade", Duration: 8 * time.Second}
	plan, err := PlanPlaylistMix(s, intent)
	if err != nil || plan.Applied || plan.NativeRecipe || plan.DurationIntentMS != 8000 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	tests := []struct {
		name   string
		change func(*MixSnapshot, *MixIntent)
	}{
		{"stale", func(_ *MixSnapshot, i *MixIntent) { i.ExpectedOrder = "stale" }},
		{"reverse", func(_ *MixSnapshot, i *MixIntent) { i.FromUID, i.ToUID = i.ToUID, i.FromUID }},
		{"same", func(_ *MixSnapshot, i *MixIntent) { i.ToUID = i.FromUID }},
		{"unknown-preset", func(_ *MixSnapshot, i *MixIntent) { i.Preset = "surprise" }},
		{"unknown-duration", func(s *MixSnapshot, _ *MixIntent) { s.Items[0].DurationMS = 0 }},
		{"fractional-millisecond", func(_ *MixSnapshot, i *MixIntent) { i.Duration = time.Nanosecond }},
		{"negative", func(_ *MixSnapshot, i *MixIntent) { i.Duration = -time.Second }},
		{"oversized", func(_ *MixSnapshot, i *MixIntent) { i.Duration = 36 * time.Second }},
		{"auto-duration", func(_ *MixSnapshot, i *MixIntent) { i.Preset = "auto" }},
		{"bad-position", func(s *MixSnapshot, _ *MixIntent) { s.Items[1].Position = 3 }},
		{"duplicate-uid", func(s *MixSnapshot, _ *MixIntent) { s.Items[1].UID = s.Items[0].UID }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := mixTestSnapshot()
			in := intent
			tt.change(&snapshot, &in)
			if _, err := PlanPlaylistMix(snapshot, in); err == nil {
				t.Fatal("accepted unsafe plan")
			}
		})
	}
}

func TestNativeRecipeGoldenAndBounds(t *testing.T) {
	items := mixTestItems()
	a, b := items[0], items[1]
	const savedNone = "CtwBChAwMTIzNDU2Nzg5YWJjZGVmEhBmZWRjYmE5ODc2NTQzMjEwUiRzcG90aWZ5OnRyYWNrOjZDR01aaWpPQVp2VFhHMjFUOHQ2UjBaJHNwb3RpZnk6dHJhY2s6Mm91RnJtTXdZaWs4blFYMm45U2VadWIkc3BvdGlmeTp0cmFjazo2Q0dNWmlqT0FadlRYRzIxVDh0NlIwaiRzcG90aWZ5OnRyYWNrOjJvdUZybU13WWlrOG5RWDJuOVNlWnUoATUAAIA/PQAAgD+RAQAAAAAAAPA/mQEAAAAAAADwPxICEAEgAQ=="
	if got := b64(nativeNoTransitionRecipe(a, b)); got != savedNone {
		t.Fatalf("native None fixture drift: %s", got)
	}
	if err := validateNativeRecipe(savedNone, a, b); err != nil {
		t.Fatal(err)
	}
	fade, err := nativeManualFadeRecipe(a, b, 570040, 0, 8000)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateNativeRecipe(b64(fade), a, b); err != nil {
		t.Fatal(err)
	}
	nanRecipe := bytes.Replace(fade, wireFloat(6, 1), wireFloat(6, float32(math.NaN())), 1)
	if err := validateNativeRecipe(b64(nanRecipe), a, b); err == nil {
		t.Fatal("accepted NaN speed in a complete recipe")
	}
	for _, v := range []struct{ a, b, d int64 }{{-1, 0, 8000}, {570041, 0, 8000}, {0, 260000, 8000}, {0, 0, 0}, {0, 0, 999}, {0, 0, 35001}, {math.MaxInt64, 0, 8000}} {
		if _, err := nativeManualFadeRecipe(a, b, v.a, v.b, v.d); err == nil {
			t.Fatalf("accepted timing %+v", v)
		}
	}
	short := b
	short.DurationMS = 10000
	if _, err := nativeManualFadeRecipe(a, short, 0, 0, 8000); err == nil {
		t.Fatal("ignored 20 percent guard")
	}
	wrong := b
	wrong.UID = "0000000000000000"
	if err := validateNativeRecipe(savedNone, a, wrong); err == nil {
		t.Fatal("accepted wrong occurrence")
	}
	for _, raw := range []string{"", "not-base64", savedNone + "\n", b64(append(fade, wireVarint(4, 1)...)), b64(append(fade, wireVarint(99, 1)...)), b64([]byte{10, 255})} {
		if err := validateNativeRecipe(raw, a, b); err == nil {
			t.Fatalf("accepted invalid recipe %q", raw)
		}
	}
	// Unknown fields, type mismatches, duplicates, and NaN speed all fail closed.
	if _, err := nativeWireMessage([]byte{0}, map[int]uint64{1: 0}); err == nil {
		t.Fatal("accepted field zero")
	}
	if _, err := nativeWireMessage(wireBytes(1, []byte("x")), map[int]uint64{1: 0}); err == nil {
		t.Fatal("accepted mismatched wire type")
	}
	if !math.IsNaN(nativeFloatValue(nativeWireField{wire: 5, b: wireFloat(1, float32(math.NaN()))[1:]})) {
		t.Fatal("float decoder unexpectedly normalized NaN")
	}
}

type mixFixture struct {
	recipe           string
	revision         string
	posts            int
	postError        bool
	ackWithoutSaving bool
	private          bool
	mixed            bool
	malformedLens    bool
	staleMetadata    bool
}

func (f *mixFixture) client(t *testing.T) *ConnectClient {
	t.Helper()
	t.Setenv("SPOGO_MIX_LAB_PLAYLIST", mixLabPlaylistID)
	t.Setenv("SPOGO_MIX_LAB_NAME", mixLabPlaylistName)
	if f.revision == "" {
		f.revision = "mix-rev"
	}
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("operationName") == "fetchPlaylist" {
			items := []any{}
			for _, i := range mixTestItems() {
				uid := i.UID
				if f.staleMetadata {
					uid = "0000000000000000"
				}
				items = append(items, map[string]any{"itemV2": map[string]any{"uid": uid, "data": map[string]any{"track": map[string]any{"uri": i.URI, "name": i.Name, "trackDuration": map[string]any{"totalMilliseconds": i.DurationMS}}}}})
			}
			return jsonResponse(200, map[string]any{"data": map[string]any{"playlistV2": map[string]any{"name": mixLabPlaylistName, "content": map[string]any{"totalCount": 2, "items": items}}}}), nil
		}
		if strings.Contains(req.URL.Path, "/permission/base") {
			level := "VIEWER"
			if f.private {
				level = "BLOCKED"
			}
			return jsonResponse(200, map[string]any{"permissionLevel": level}), nil
		}
		if req.Header.Get("Spotify-Apply-Lenses") != "mix" || req.URL.Query().Get("spotify-apply-lenses") != "mix" {
			t.Fatal("missing required mix header/query")
		}
		if req.Method == http.MethodPost {
			if req.URL.Path != "/playlist/v2/playlist/"+mixLabPlaylistID+"/signals" {
				t.Fatal("unexpected write endpoint")
			}
			f.posts++
			if f.postError {
				return nil, errors.New("transport interrupted after possible delivery")
			}
			var body struct {
				BaseRevision   string `json:"baseRevision"`
				EmittedSignals []struct {
					Identifier    string `json:"identifier"`
					Data          string `json:"data"`
					ClientPayload string `json:"clientPayload"`
				} `json:"emittedSignals"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.BaseRevision != "base-rev" || len(body.EmittedSignals) != 1 {
				t.Fatal("unexpected signal envelope")
			}
			signalData, err := base64Decode(body.EmittedSignals[0].Data)
			if err != nil {
				t.Fatal(err)
			}
			fields, err := nativeWireMessage(signalData, map[int]uint64{1: 2, 3: 2})
			if err != nil || string(fields[1].b) != "mix" {
				t.Fatalf("wrong native signal binding: %v", err)
			}
			if body.EmittedSignals[0].Identifier == "set-transition" {
				uid, _ := hex.DecodeString(mixTestItems()[0].UID)
				if !bytes.Equal(fields[3].b, uid) {
					t.Fatal("signal did not bind outgoing item UID bytes")
				}
			}
			if !f.ackWithoutSaving {
				signal := body.EmittedSignals[0]
				if signal.Identifier == "mix-state" {
					f.mixed = true
				} else {
					data, err := base64Decode(signal.ClientPayload)
					if err != nil {
						t.Fatal(err)
					}
					payload, err := nativeWireMessage(data, map[int]uint64{1: 2})
					if err != nil {
						t.Fatal(err)
					}
					f.recipe = string(payload[1].b)
				}
				f.revision = "next-mix-rev"
			}
			return jsonResponse(200, map[string]any{}), nil
		}
		attrs := []any{map[string]any{"key": "mix", "value": "false"}, map[string]any{"key": "has-custom-transitions", "value": "false"}}
		if f.mixed {
			attrs[0] = map[string]any{"key": "mix", "value": "true"}
		}
		if f.recipe != "" {
			attrs[1] = map[string]any{"key": "has-custom-transitions", "value": "true"}
		}
		rows := []any{}
		for n, i := range mixTestItems() {
			uid, _ := hex.DecodeString(i.UID)
			a := map[string]any{"itemId": b64(uid)}
			if n == 0 && f.recipe != "" {
				a["formatAttributes"] = []any{map[string]any{"key": "automix.auto_transition_recipe", "value": f.recipe}}
			}
			rows = append(rows, map[string]any{"uri": i.URI, "attributes": a})
		}
		code := 200
		if f.malformedLens {
			code = 500
		}
		return jsonResponse(200, map[string]any{"revision": "base-rev", "length": 2, "attributes": map[string]any{"name": mixLabPlaylistName, "formatAttributes": attrs}, "capabilities": map[string]any{"canMixPlaylist": true}, "contents": map[string]any{"pos": 0, "items": rows}, "appliedLenses": map[string]any{"states": []any{map[string]any{"identifier": "mix", "revision": f.revision, "status": map[string]any{"httpCode": code}}}}}), nil
	})
	client := newConnectClientForTests(transport)
	client.hashes.hashes["fetchPlaylist"] = "hash"
	return client
}

func base64Decode(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

func mixTestWrite() NativeMixWrite {
	s := mixTestSnapshot()
	return NativeMixWrite{PlaylistID: mixLabPlaylistID, ExpectedName: mixLabPlaylistName, ExpectedRevision: "base-rev", ExpectedMixRevision: "mix-rev", ExpectedOrder: s.OrderFingerprint, FromUID: s.Items[0].UID, ToUID: s.Items[1].UID, Preset: "none"}
}

func TestNativeMixWriteVerifiedReadback(t *testing.T) {
	f := mixFixture{private: true, mixed: true}
	client := f.client(t)
	result, err := client.NativePlaylistMix(context.Background(), mixTestWrite())
	if err != nil || !result.Applied || !result.Acknowledged || !result.Verified || f.posts != 1 || result.After.Items[0].DurationMS != 578040 {
		t.Fatalf("result=%+v posts=%d err=%v", result, f.posts, err)
	}
	if result.After.NativeRevision != "base-rev" || result.After.MixRevision != "next-mix-rev" {
		t.Fatal("base and mix revisions conflated")
	}
}

func TestNativeMixRequiresLocalAuthorizationBeforeNetwork(t *testing.T) {
	t.Setenv("SPOGO_MIX_LAB_PLAYLIST", "")
	t.Setenv("SPOGO_MIX_LAB_NAME", "")
	if _, err := (&ConnectClient{}).NativePlaylistMix(context.Background(), mixTestWrite()); err == nil || !strings.Contains(err.Error(), "local SPOGO_MIX_LAB_PLAYLIST") {
		t.Fatalf("missing authorization did not fail offline: %v", err)
	}
}

func TestNativeMixEnableAndExplicitFadeEnvelope(t *testing.T) {
	for _, preset := range []string{"enable", "fade"} {
		t.Run(preset, func(t *testing.T) {
			f := mixFixture{private: true, mixed: preset != "enable"}
			w := mixTestWrite()
			w.Preset = preset
			if preset == "fade" {
				w.StartAMS = 570040
				w.StartBMS = 0
				w.DurationMS = 8000
			}
			r, err := f.client(t).NativePlaylistMix(context.Background(), w)
			if err != nil || !r.Verified || !r.Applied || f.posts != 1 {
				t.Fatalf("%+v err=%v", r, err)
			}
			if preset == "fade" {
				expected, err := nativeManualFadeRecipe(mixTestItems()[0], mixTestItems()[1], 570040, 0, 8000)
				if err != nil || r.RecipeBase64 != b64(expected) {
					t.Fatal("native fade recipe mismatch")
				}
			}
		})
	}
}

func TestNativeMixWriteGuardsAndNoRetry(t *testing.T) {
	tests := []struct {
		name      string
		change    func(*mixFixture, *NativeMixWrite)
		wantPosts int
	}{
		{"wrong-id", func(_ *mixFixture, w *NativeMixWrite) { w.PlaylistID = "2222222222222222222222" }, 0},
		{"wrong-name", func(_ *mixFixture, w *NativeMixWrite) { w.ExpectedName = "other" }, 0},
		{"stale-base", func(_ *mixFixture, w *NativeMixWrite) { w.ExpectedRevision = "old" }, 0},
		{"stale-mix", func(_ *mixFixture, w *NativeMixWrite) { w.ExpectedMixRevision = "old" }, 0},
		{"missing-mix", func(_ *mixFixture, w *NativeMixWrite) { w.ExpectedMixRevision = "" }, 0},
		{"stale-order", func(_ *mixFixture, w *NativeMixWrite) { w.ExpectedOrder = "old" }, 0},
		{"not-private", func(f *mixFixture, _ *NativeMixWrite) { f.private = false }, 0},
		{"not-mixed", func(f *mixFixture, _ *NativeMixWrite) { f.mixed = false }, 0},
		{"unhealthy-lens", func(f *mixFixture, _ *NativeMixWrite) { f.malformedLens = true }, 0},
		{"metadata-order", func(f *mixFixture, _ *NativeMixWrite) { f.staleMetadata = true }, 0},
		{"wrong-pair", func(_ *mixFixture, w *NativeMixWrite) { w.ToUID = w.FromUID }, 0},
		{"unknown-preset", func(_ *mixFixture, w *NativeMixWrite) { w.Preset = "slam" }, 0},
		{"auto-empty", func(_ *mixFixture, w *NativeMixWrite) { w.Preset = "auto" }, 0},
		{"ack-is-not-proof", func(f *mixFixture, _ *NativeMixWrite) { f.ackWithoutSaving = true }, 1},
		{"uncertain-do-not-retry", func(f *mixFixture, _ *NativeMixWrite) { f.postError = true }, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := mixFixture{private: true, mixed: true}
			w := mixTestWrite()
			tt.change(&f, &w)
			result, err := f.client(t).NativePlaylistMix(context.Background(), w)
			if err == nil || result.Applied || f.posts != tt.wantPosts {
				t.Fatalf("result=%+v posts=%d err=%v", result, f.posts, err)
			}
		})
	}
}

func TestNativeMixDryRunAndClearRestore(t *testing.T) {
	f := mixFixture{private: true, mixed: true}
	c := f.client(t)
	w := mixTestWrite()
	w.DryRun = true
	r, err := c.NativePlaylistMix(context.Background(), w)
	if err != nil || r.Applied || r.Acknowledged || f.posts != 0 {
		t.Fatalf("dry run: %+v %v", r, err)
	}
	f.recipe = r.RecipeBase64
	w.DryRun = false
	w.Preset = "auto"
	r, err = c.NativePlaylistMix(context.Background(), w)
	if err != nil || !r.Verified || f.recipe != "" {
		t.Fatalf("clear: %+v %v", r, err)
	}
	w.Preset = "restore"
	w.ExpectedMixRevision = "next-mix-rev"
	w.RecipeBase64 = b64(nativeNoTransitionRecipe(mixTestItems()[0], mixTestItems()[1]))
	r, err = c.NativePlaylistMix(context.Background(), w)
	if err != nil || !r.Verified || f.recipe != w.RecipeBase64 {
		t.Fatalf("restore: %+v %v", r, err)
	}
}
