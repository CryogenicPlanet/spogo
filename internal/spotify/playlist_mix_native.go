package spotify

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
)

const nativeSpotifyBase = "https://spclient.wg.spotify.com"

var nativePlaylistID = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)
var nativeItemUID = regexp.MustCompile(`^(?:[0-9a-fA-F]{16}|[0-9a-fA-F]{32})$`)

func (c *ConnectClient) nativeJSON(ctx context.Context, method, path string, body any) (map[string]any, error) {
	if c.session == nil {
		return nil, errors.New("connect client not initialized")
	}
	auth, err := c.session.auth(ctx)
	if err != nil {
		return nil, err
	}
	var data []byte
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, nativeSpotifyBase+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	applyRequestHeaders(req, requestHeaders{AccessToken: auth.AccessToken, ClientToken: auth.ClientToken, ClientVersion: auth.ClientVersion, Accept: "application/json", ContentType: "application/json", AppPlatform: defaultSpotifyAppPlatform})
	if strings.HasPrefix(req.URL.Path, "/playlist/v2/playlist/") {
		req.Header.Set("Spotify-Apply-Lenses", "mix")
	}
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, apiErrorFromResponse(resp)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 8<<20 {
		return nil, errors.New("native playlist response exceeds 8 MiB")
	}
	if len(data) == 0 {
		return map[string]any{}, nil
	}
	var result map[string]any
	if err = json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("native response is not JSON: %w", err)
	}
	return result, nil
}

func (c *ConnectClient) PlaylistMixSnapshot(ctx context.Context, id string) (MixSnapshot, error) {
	if !nativePlaylistID.MatchString(id) {
		return MixSnapshot{}, errors.New("invalid native playlist ID")
	}
	raw, err := c.nativeJSON(ctx, "GET", "/playlist/v2/playlist/"+id+"?decorate=revision,length,attributes,timestamp,owner,capabilities&spotify-apply-lenses=mix", nil)
	if err != nil {
		return MixSnapshot{}, err
	}
	attrs, _ := getMap(raw, "attributes")
	contents, _ := getMap(raw, "contents")
	caps, _ := getMap(raw, "capabilities")
	rows, _ := contents["items"].([]any)
	if getBool(contents, "truncated") || getInt(contents, "pos") != 0 || len(rows) != getInt(raw, "length") {
		return MixSnapshot{}, errors.New("native playlist read is incomplete; refusing ambiguous adjacency")
	}
	result := MixSnapshot{PlaylistURI: "spotify:playlist:" + id, Name: getString(attrs, "name"), NativeRevision: getString(raw, "revision"), CanMix: getBool(caps, "canMixPlaylist"), NativeMixState: "unknown", NativeTransitions: "native-item-attributes", FingerprintKind: "sha256-of-observed-ordered-occurrences-not-a-server-snapshot", Items: []MixOccurrence{}}
	if result.NativeRevision == "" {
		return MixSnapshot{}, errors.New("native playlist revision missing")
	}
	uids := map[string]bool{}
	for i, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			return MixSnapshot{}, errors.New("invalid native playlist row")
		}
		a, _ := getMap(row, "attributes")
		uidBytes, err := base64.StdEncoding.DecodeString(getString(a, "itemId"))
		if err != nil || len(uidBytes) == 0 {
			return MixSnapshot{}, errors.New("native occurrence ID missing or invalid")
		}
		uid := hex.EncodeToString(uidBytes)
		if uids[uid] {
			return MixSnapshot{}, errors.New("duplicate native occurrence UID")
		}
		uids[uid] = true
		format := nativeFormatAttributes(a)
		result.Items = append(result.Items, MixOccurrence{Position: i + 1, UID: uid, URI: getString(row, "uri"), RecipeBase64: format["automix.auto_transition_recipe"], BackendRecipeBase64: format["automix.backend_auto_transition"]})
	}
	result.NativeAttributes = nativeFormatAttributes(attrs)
	switch result.NativeAttributes["mix"] {
	case "true":
		result.NativeMixState = "mixed"
	case "false":
		result.NativeMixState = "unmixed"
	}
	lenses, _ := getMap(raw, "appliedLenses")
	states, _ := lenses["states"].([]any)
	for _, v := range states {
		m, _ := v.(map[string]any)
		if id := getString(m, "identifier"); id != "" {
			status, _ := getMap(m, "status")
			state := MixLensState{Identifier: id, Revision: getString(m, "revision"), HTTPCode: getInt(status, "httpCode")}
			result.LensStates = append(result.LensStates, state)
			if state.HTTPCode >= 200 && state.HTTPCode < 300 {
				result.AppliedLenses = append(result.AppliedLenses, id)
			}
		}
	}
	result.OrderFingerprint = mixOrderFingerprint(result.PlaylistURI, result.Items)
	result.MixRevision = "absent"
	for _, state := range result.LensStates {
		if state.Identifier == "mix" {
			if state.HTTPCode != http.StatusOK || state.Revision == "" {
				return MixSnapshot{}, errors.New("mix lens failed or omitted its revision; refusing uncertain native state")
			}
			result.MixRevision = state.Revision
		}
	}
	metadata, err := c.playlistMixSnapshotLegacy(ctx, id)
	if err != nil {
		return MixSnapshot{}, fmt.Errorf("native order read, but occurrence metadata could not be verified: %w", err)
	}
	if metadata.OrderFingerprint != result.OrderFingerprint {
		return MixSnapshot{}, errors.New("native and metadata playlist order differ; inspect again")
	}
	for i := range result.Items {
		result.Items[i].Name = metadata.Items[i].Name
		result.Items[i].DurationMS = metadata.Items[i].DurationMS
	}
	return result, nil
}

func nativeFormatAttributes(attrs map[string]any) map[string]string {
	result := map[string]string{}
	rows, _ := attrs["formatAttributes"].([]any)
	for _, v := range rows {
		m, ok := v.(map[string]any)
		if ok {
			result[getString(m, "key")] = getString(m, "value")
		}
	}
	return result
}

type NativeMixWrite struct {
	PlaylistID          string
	ExpectedName        string
	ExpectedRevision    string
	ExpectedMixRevision string
	ExpectedOrder       string
	FromUID             string
	ToUID               string
	Preset              string
	RecipeBase64        string
	StartAMS            int64
	StartBMS            int64
	DurationMS          int64
	BackupDir           string
	DryRun              bool
}

type NativeMixResult struct {
	Status       string       `json:"status"`
	Acknowledged bool         `json:"acknowledged"`
	Applied      bool         `json:"applied"`
	Verified     bool         `json:"verified"`
	Operation    string       `json:"operation"`
	PlaylistURI  string       `json:"playlist_uri"`
	FromUID      string       `json:"from_uid,omitempty"`
	ToUID        string       `json:"to_uid,omitempty"`
	RecipeBase64 string       `json:"recipe_base64,omitempty"`
	BackupPath   string       `json:"backup_path,omitempty"`
	After        *MixSnapshot `json:"after,omitempty"`
}

type nativeMixWriter interface {
	NativePlaylistMix(context.Context, NativeMixWrite) (NativeMixResult, error)
}

func WriteNativePlaylistMix(ctx context.Context, api API, input NativeMixWrite) (NativeMixResult, error) {
	if c, ok := api.(nativeMixWriter); ok {
		return c.NativePlaylistMix(ctx, input)
	}
	return NativeMixResult{}, errors.New("native Mix writes require --engine connect")
}
func (c *autoClient) NativePlaylistMix(ctx context.Context, i NativeMixWrite) (NativeMixResult, error) {
	return WriteNativePlaylistMix(ctx, c.primary, i)
}
func (c *fallbackClient) NativePlaylistMix(ctx context.Context, i NativeMixWrite) (NativeMixResult, error) {
	return WriteNativePlaylistMix(ctx, c.connect, i)
}

// NativePlaylistMix is intentionally lab-only until the private protocol has
// broader validation. It does not start playback, alter global crossfade, or
// retry a mutation whose delivery is uncertain.
func (c *ConnectClient) NativePlaylistMix(ctx context.Context, in NativeMixWrite) (NativeMixResult, error) {
	labID, labName := os.Getenv("SPOGO_MIX_LAB_PLAYLIST"), os.Getenv("SPOGO_MIX_LAB_NAME")
	if !nativePlaylistID.MatchString(labID) || !strings.HasPrefix(labName, "Mix Lab — CLI Test — ") || in.PlaylistID != labID || in.ExpectedName != labName {
		return NativeMixResult{}, errors.New("native Mix writes require explicit local SPOGO_MIX_LAB_PLAYLIST and SPOGO_MIX_LAB_NAME authorization matching this exact private test playlist")
	}
	if !in.DryRun && strings.TrimSpace(in.BackupDir) == "" {
		return NativeMixResult{}, errors.New("--backup-dir pointing to an existing private directory is required for --apply")
	}
	if in.Preset != "fade" && (in.StartAMS != 0 || in.StartBMS != 0 || in.DurationMS != 0) {
		return NativeMixResult{}, errors.New("explicit cue/duration values are only supported for manual Fade")
	}
	if in.Preset != "restore" && in.RecipeBase64 != "" {
		return NativeMixResult{}, errors.New("recipe bytes are only accepted for a guarded restore")
	}
	before, err := c.PlaylistMixSnapshot(ctx, in.PlaylistID)
	if err != nil {
		return NativeMixResult{}, err
	}
	if before.Name != in.ExpectedName {
		return NativeMixResult{}, errors.New("experimental native Mix writes are limited to an exactly named Mix Lab — CLI Test — playlist")
	}
	if in.ExpectedRevision == "" || before.NativeRevision != in.ExpectedRevision || in.ExpectedOrder == "" || before.OrderFingerprint != in.ExpectedOrder {
		return NativeMixResult{}, errors.New("playlist revision/order changed; inspect again")
	}
	if in.ExpectedMixRevision == "" || before.MixRevision != in.ExpectedMixRevision {
		return NativeMixResult{}, errors.New("mix lens revision changed or was not supplied; inspect again")
	}
	if !before.CanMix {
		return NativeMixResult{}, errors.New("Spotify has not granted canMixPlaylist")
	}
	permission, err := c.nativeJSON(ctx, "GET", "/playlist-permission/v1/playlist/"+in.PlaylistID+"/permission/base", nil)
	if err != nil {
		return NativeMixResult{}, err
	}
	if getString(permission, "permissionLevel") != "BLOCKED" {
		return NativeMixResult{}, errors.New("test playlist must be private (BLOCKED base permission)")
	}
	var signal map[string]any
	result := NativeMixResult{Status: "dry_run", Operation: in.Preset, PlaylistURI: before.PlaylistURI, FromUID: in.FromUID, ToUID: in.ToUID}
	alreadyConfigured := false
	switch in.Preset {
	case "enable":
		alreadyConfigured = before.NativeMixState == "mixed" && before.MixRevision != "absent"
		// Native setMixState(true): signal data lens_identifier='mix',
		// client payload PlaylistMixed{playlist_mixed:true}.
		signal = map[string]any{"identifier": "mix-state", "data": b64(wireBytes(1, []byte("mix"))), "clientPayload": b64(wireVarint(1, 1))}
	case "none", "auto", "restore", "fade":
		if before.NativeMixState != "mixed" || before.MixRevision == "absent" {
			return NativeMixResult{}, errors.New("enable native mixing before writing a pair transition")
		}
		planPreset := in.Preset
		if planPreset == "restore" || planPreset == "fade" {
			planPreset = "none"
		}
		_, err := PlanPlaylistMix(before, MixIntent{FromUID: in.FromUID, ToUID: in.ToUID, ExpectedOrder: in.ExpectedOrder, Preset: planPreset})
		if err != nil {
			return NativeMixResult{}, err
		}
		var from, to MixOccurrence
		for i, row := range before.Items {
			if row.UID == in.FromUID {
				from, to = row, before.Items[i+1]
				break
			}
		}
		if !nativeItemUID.MatchString(from.UID) || !nativeItemUID.MatchString(to.UID) {
			return NativeMixResult{}, errors.New("native item UIDs must be 8- or 16-byte hex values")
		}
		if in.Preset == "auto" && from.RecipeBase64 == "" {
			return NativeMixResult{}, errors.New("no saved custom transition to clear; auto would be an unverifiable no-op")
		}
		if from.RecipeBase64 != "" {
			if err := validateNativeRecipe(from.RecipeBase64, from, to); err != nil {
				return NativeMixResult{}, fmt.Errorf("existing custom transition cannot be safely restored; refusing to overwrite or clear it: %w", err)
			}
		}
		uid, _ := hex.DecodeString(from.UID)
		data := append(wireBytes(1, []byte("mix")), wireBytes(3, uid)...)
		var payload []byte
		if in.Preset == "none" {
			recipe := nativeNoTransitionRecipe(from, to)
			result.RecipeBase64 = b64(recipe)
			payload = wireBytes(1, []byte(result.RecipeBase64))
		}
		if in.Preset == "restore" {
			if err := validateNativeRecipe(in.RecipeBase64, from, to); err != nil {
				return NativeMixResult{}, fmt.Errorf("saved native recipe rejected: %w", err)
			}
			result.RecipeBase64 = in.RecipeBase64
			payload = wireBytes(1, []byte(result.RecipeBase64))
		}
		if in.Preset == "fade" {
			recipe, err := nativeManualFadeRecipe(from, to, in.StartAMS, in.StartBMS, in.DurationMS)
			if err != nil {
				return NativeMixResult{}, err
			}
			result.RecipeBase64 = b64(recipe)
			payload = wireBytes(1, []byte(result.RecipeBase64))
		}
		if result.RecipeBase64 != "" {
			if err := validateNativeRecipe(result.RecipeBase64, from, to); err != nil {
				return NativeMixResult{}, err
			}
		}
		alreadyConfigured = from.RecipeBase64 == result.RecipeBase64
		signal = map[string]any{"identifier": "set-transition", "data": b64(data), "clientPayload": b64(payload)}
	default:
		return NativeMixResult{}, errors.New("native experimental operations are enable, none, auto, restore, fade")
	}
	if alreadyConfigured {
		result.Status, result.Verified, result.After = "already_configured", true, &before
		return result, nil
	}
	if in.DryRun {
		return result, nil
	}
	result.Status = "backup_failed"
	result.BackupPath, err = saveNativeMixBackup(in.BackupDir, before)
	if err != nil {
		return result, fmt.Errorf("no signal sent: prewrite rollback snapshot failed: %w", err)
	}
	// Disk I/O may take time. Recheck the exact snapshot we backed up before
	// sending anything; this is still not an atomic server-side compare-and-swap.
	result.Status = "prewrite_recheck_failed"
	current, err := c.PlaylistMixSnapshot(ctx, in.PlaylistID)
	if err != nil {
		return result, fmt.Errorf("no signal sent: prewrite reinspection failed: %w", err)
	}
	if current.Name != before.Name || current.OrderFingerprint != before.OrderFingerprint || current.NativeRevision != before.NativeRevision || current.MixRevision != before.MixRevision || current.NativeMixState != before.NativeMixState || !current.CanMix {
		return result, errors.New("no signal sent: playlist or mix state changed while saving the rollback snapshot; inspect again")
	}
	if err := unchangedNativeCustomRecipes(before, current, ""); err != nil {
		return result, fmt.Errorf("no signal sent: custom recipes changed while saving the rollback snapshot: %w", err)
	}
	permission, err = c.nativeJSON(ctx, "GET", "/playlist-permission/v1/playlist/"+in.PlaylistID+"/permission/base", nil)
	if err != nil || getString(permission, "permissionLevel") != "BLOCKED" {
		return result, errors.New("no signal sent: private permission could not be reconfirmed after saving the rollback snapshot")
	}
	result.Status = "delivery_uncertain"
	query := url.Values{"spotify-apply-lenses": []string{"mix"}}
	_, err = c.nativeJSON(ctx, "POST", "/playlist/v2/playlist/"+in.PlaylistID+"/signals?"+query.Encode(), map[string]any{"baseRevision": before.NativeRevision, "emittedSignals": []any{signal}, "wantContentOnError": true})
	if err != nil {
		return result, fmt.Errorf("native Mix mutation response failed; inspect before retrying: %w", err)
	}
	result.Acknowledged = true
	result.Status = "acknowledged_unverified"
	after, err := c.PlaylistMixSnapshot(ctx, in.PlaylistID)
	if err != nil {
		return result, fmt.Errorf("write acknowledged but readback failed: %w", err)
	}
	result.After = &after
	if after.OrderFingerprint != before.OrderFingerprint || after.Name != before.Name || after.NativeRevision != before.NativeRevision || after.MixRevision == "absent" || after.NativeMixState != "mixed" {
		return result, errors.New("playlist identity/order/base revision changed or mix lens missing; verification failed")
	}
	exceptUID := in.FromUID
	if in.Preset == "enable" {
		exceptUID = ""
	}
	if err := unchangedNativeCustomRecipes(before, after, exceptUID); err != nil {
		return result, fmt.Errorf("non-target custom transition changed; verification failed: %w", err)
	}
	if in.Preset == "enable" {
		result.Verified = after.NativeMixState == "mixed"
	} else {
		for _, row := range after.Items {
			if row.UID == in.FromUID {
				result.Verified = row.RecipeBase64 == result.RecipeBase64
			}
		}
		if in.Preset != "auto" && after.NativeAttributes["has-custom-transitions"] != "true" {
			result.Verified = false
		}
	}
	if !result.Verified {
		return result, errors.New("native Mix write was not confirmed by persisted recipe readback")
	}
	result.Applied = true
	result.Status = "verified_saved_state"
	return result, nil
}

// Compare saved custom bytes only: a native computed Auto baseline may change
// independently and is not a user-authored override we should preserve.
func unchangedNativeCustomRecipes(before, after MixSnapshot, exceptUID string) error {
	if len(before.Items) != len(after.Items) {
		return errors.New("occurrence count differs")
	}
	for i, row := range before.Items {
		if row.UID != after.Items[i].UID || row.URI != after.Items[i].URI {
			return errors.New("ordered occurrence identity differs")
		}
		if row.UID != exceptUID && row.RecipeBase64 != after.Items[i].RecipeBase64 {
			return fmt.Errorf("saved custom recipe at position %d differs", row.Position)
		}
	}
	return nil
}

func b64(v []byte) string { return base64.StdEncoding.EncodeToString(v) }
func wireVarint(field int, value uint64) []byte {
	var buf [20]byte
	n := binary.PutUvarint(buf[:], uint64(field<<3))
	n += binary.PutUvarint(buf[n:], value)
	return append([]byte(nil), buf[:n]...)
}
func wireBytes(field int, value []byte) []byte {
	var buf [20]byte
	n := binary.PutUvarint(buf[:], uint64(field<<3|2))
	n += binary.PutUvarint(buf[n:], uint64(len(value)))
	return append(append([]byte(nil), buf[:n]...), value...)
}
func wireFloat(field int, value float32) []byte {
	b := []byte{byte(field<<3 | 5), 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(b[1:], math.Float32bits(value))
	return b
}
func wireDouble(field int, value float64) []byte {
	var buf [10]byte
	n := binary.PutUvarint(buf[:], uint64(field<<3|1))
	b := append([]byte(nil), buf[:n]...)
	var v [8]byte
	binary.LittleEndian.PutUint64(v[:], math.Float64bits(value))
	return append(b, v[:]...)
}

// A no-transition override binds both playlist occurrences explicitly. Values
// follow the native editor's None recipe: duration=1ms, zero cue points/bars,
// no beatmatch, unit speed, preset id None=0 and isPresetIdOverride=true.
func nativeNoTransitionRecipe(a, b MixOccurrence) []byte {
	return nativeTransitionRecipe(a, b, 0, 0, 1, 0, false)
}

func nativeTransitionRecipe(a, b MixOccurrence, startA, startB, duration int64, presetID uint64, overlapOverride bool) []byte {
	var overlap []byte
	for _, p := range []struct {
		f int
		s string
	}{{1, a.UID}, {2, b.UID}, {10, a.URI}, {11, b.URI}, {12, a.URI}, {13, b.URI}} {
		overlap = append(overlap, wireBytes(p.f, []byte(p.s))...)
	}
	if startA != 0 {
		overlap = append(overlap, wireVarint(3, uint64(startA))...)
	}
	if startB != 0 {
		overlap = append(overlap, wireVarint(4, uint64(startB))...)
	}
	overlap = append(overlap, wireVarint(5, uint64(duration))...)
	overlap = append(overlap, wireFloat(6, 1)...)
	overlap = append(overlap, wireFloat(7, 1)...)
	overlap = append(overlap, wireDouble(18, 1)...)
	overlap = append(overlap, wireDouble(19, 1)...)
	result := wireBytes(1, overlap)
	// Preset type FADE=1; id0 is omitted by normal protobuf default encoding.
	preset := wireVarint(2, 1)
	if presetID != 0 {
		preset = append(wireVarint(1, presetID), preset...)
	}
	result = append(result, wireBytes(2, preset)...)
	if overlapOverride {
		result = append(result, wireVarint(3, 1)...)
	}
	return append(result, wireVarint(4, 1)...)
}
