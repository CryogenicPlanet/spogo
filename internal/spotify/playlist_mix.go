package spotify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// General writes deliberately fail closed. The separate native subcommand is
// hard-locked to the approved private lab; HTTP success alone is not proof.
var ErrNativeMixUnsupported = errors.New("general_mix_writes_disabled: use set --dry-run for intent planning; native writes are restricted to the approved private Mix Lab playlist; no settings changed")

type MixCapabilities struct {
	AdjacencyInspection bool     `json:"adjacency_inspection"`
	IntentPlanning      bool     `json:"intent_planning"`
	NativeMixRead       bool     `json:"native_mix_read"`
	NativeMixWrite      bool     `json:"native_mix_write"`
	NativeWriteScope    string   `json:"native_write_scope"`
	AudioPreview        bool     `json:"audio_preview"`
	Limitations         []string `json:"limitations"`
}

func PlaylistMixCapabilities() MixCapabilities {
	return MixCapabilities{
		AdjacencyInspection: true,
		IntentPlanning:      true,
		NativeMixRead:       true,
		NativeMixWrite:      true,
		NativeWriteScope:    "approved-private-lab-only",
		Limitations: []string{
			"Inspect reads saved native transition recipes and mix lens revisions, not the computed automatic baseline.",
			"Plans are local intent, not Spotify transition recipes; nothing is applied.",
			"The native command is experimental and hard-locked to the approved private lab; general set without --dry-run fails closed.",
			"Native lab operations: enable mixing, None, clear to Auto, explicit-cue non-beatmatched Fade, and guarded saved-recipe restore.",
			"Every --apply requires an explicit existing private --backup-dir; actual writes first save a durable 0600 rollback snapshot (Unix only).",
			"No audio playback or preview is performed; persisted recipe verification is not an audible quality test.",
			"Spotify says mixed playlists play as ordinary playlists over Spotify Connect.",
		},
	}
}

// MixOccurrence preserves playlist occurrence identity, including duplicate
// tracks and unavailable/non-music rows. Never collapse this into track IDs.
type MixOccurrence struct {
	Position            int    `json:"position"` // One-based, including unsupported rows.
	UID                 string `json:"uid"`
	URI                 string `json:"uri"`
	Name                string `json:"name,omitempty"`
	DurationMS          int    `json:"duration_ms,omitempty"`
	RecipeBase64        string `json:"recipe_base64,omitempty"`
	BackendRecipeBase64 string `json:"backend_recipe_base64,omitempty"`
}

type MixSnapshot struct {
	PlaylistURI       string            `json:"playlist_uri"`
	Name              string            `json:"name,omitempty"`
	OrderFingerprint  string            `json:"order_fingerprint"`
	FingerprintKind   string            `json:"fingerprint_kind"`
	NativeMixState    string            `json:"native_mix_state"`
	NativeTransitions string            `json:"native_transitions"`
	Items             []MixOccurrence   `json:"items"`
	NativeRevision    string            `json:"native_revision,omitempty"`
	CanMix            bool              `json:"can_mix"`
	NativeAttributes  map[string]string `json:"native_attributes,omitempty"`
	AppliedLenses     []string          `json:"applied_lenses,omitempty"`
	MixMetadata       map[string]any    `json:"mix_metadata,omitempty"`
	LensStates        []MixLensState    `json:"lens_states,omitempty"`
	MixRevision       string            `json:"mix_revision"`
}

type MixLensState struct {
	Identifier string `json:"identifier"`
	Revision   string `json:"revision,omitempty"`
	HTTPCode   int    `json:"http_code"`
}

type playlistMixInspector interface {
	PlaylistMixSnapshot(context.Context, string) (MixSnapshot, error)
}

// InspectPlaylistMix uses an optional interface to leave the existing API and
// third-party mocks backward-compatible. It never falls back to lossy Web API
// rows, which do not expose the occurrence IDs needed to bind a transition.
func InspectPlaylistMix(ctx context.Context, api API, playlistID string) (MixSnapshot, error) {
	if inspector, ok := api.(playlistMixInspector); ok {
		return inspector.PlaylistMixSnapshot(ctx, playlistID)
	}
	return MixSnapshot{}, fmt.Errorf("playlist occurrence inspection unavailable for this engine; use --engine connect")
}

func (c *autoClient) PlaylistMixSnapshot(ctx context.Context, id string) (MixSnapshot, error) {
	return InspectPlaylistMix(ctx, c.primary, id)
}

func (c *fallbackClient) PlaylistMixSnapshot(ctx context.Context, id string) (MixSnapshot, error) {
	return InspectPlaylistMix(ctx, c.connect, id)
}

func (c *ConnectClient) playlistMixSnapshotLegacy(ctx context.Context, playlistID string) (MixSnapshot, error) {
	const pageSize = 100
	result := MixSnapshot{
		PlaylistURI:       "spotify:playlist:" + playlistID,
		FingerprintKind:   "sha256-of-observed-ordered-occurrences-not-a-server-snapshot",
		NativeMixState:    "unavailable",
		NativeTransitions: "unavailable",
		Items:             []MixOccurrence{},
	}
	total := -1
	uids := map[string]bool{}
	for offset := 0; ; {
		payload, err := c.graphQL(ctx, "fetchPlaylist", playlistTrackVariables(playlistID, pageSize, offset))
		if err != nil {
			return MixSnapshot{}, err
		}
		playlist, ok := getMap(payload, "data", "playlistV2")
		if !ok {
			return MixSnapshot{}, errors.New("playlist response missing")
		}
		content, ok := getMap(playlist, "content")
		if !ok {
			return MixSnapshot{}, errors.New("playlist content missing")
		}
		if _, ok := content["totalCount"]; !ok {
			return MixSnapshot{}, errors.New("playlist total count missing")
		}
		pageTotal := getInt(content, "totalCount")
		if pageTotal < 0 || pageTotal > 10000 {
			return MixSnapshot{}, errors.New("playlist size outside safe inspection limit (0–10000)")
		}
		if total < 0 {
			total, result.Name = pageTotal, getString(playlist, "name")
		} else if total != pageTotal {
			return MixSnapshot{}, errors.New("playlist size changed during inspection; retry")
		}
		rawItems, ok := content["items"].([]any)
		if !ok || (len(rawItems) == 0 && offset < total) || offset+len(rawItems) > total {
			return MixSnapshot{}, errors.New("incomplete or inconsistent playlist page; refusing ambiguous adjacency")
		}
		for i, raw := range rawItems {
			row, ok := raw.(map[string]any)
			if !ok {
				return MixSnapshot{}, errors.New("malformed playlist occurrence")
			}
			wrapper, _ := row["itemV2"].(map[string]any)
			uid := getString(wrapper, "uid")
			if uid == "" {
				uid = getString(row, "uid")
			}
			if uid == "" || uids[uid] {
				return MixSnapshot{}, errors.New("missing or repeated occurrence UID; refusing ambiguous adjacency")
			}
			uids[uid] = true
			data, _ := wrapper["data"].(map[string]any)
			if track, ok := data["track"].(map[string]any); ok {
				data = track
			}
			metadata, _ := extractItem(data, "track")
			result.Items = append(result.Items, MixOccurrence{
				Position: offset + i + 1, UID: uid, URI: playlistTrackURI(data),
				Name: getString(data, "name"), DurationMS: metadata.DurationMS,
			})
		}
		offset += len(rawItems)
		if offset == total {
			break
		}
	}
	result.OrderFingerprint = mixOrderFingerprint(result.PlaylistURI, result.Items)
	return result, nil
}

func mixOrderFingerprint(playlistURI string, items []MixOccurrence) string {
	rows := make([][2]string, len(items))
	for i, item := range items {
		rows[i] = [2]string{item.UID, item.URI}
	}
	encoded, _ := json.Marshal(struct {
		Playlist string
		Rows     [][2]string
	}{playlistURI, rows})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

type MixIntent struct {
	FromUID       string
	ToUID         string
	ExpectedOrder string
	Preset        string
	Duration      time.Duration
}

type MixPlan struct {
	Status           string        `json:"status"`
	Applied          bool          `json:"applied"`
	NativeRecipe     bool          `json:"native_recipe"`
	PlaylistURI      string        `json:"playlist_uri"`
	OrderFingerprint string        `json:"order_fingerprint"`
	From             MixOccurrence `json:"from"`
	To               MixOccurrence `json:"to"`
	PresetIntent     string        `json:"preset_intent"`
	DurationIntentMS int64         `json:"duration_intent_ms,omitempty"`
	Warning          string        `json:"warning"`
}

var catalogTrackURI = regexp.MustCompile(`^spotify:track:[A-Za-z0-9]{22}$`)

// PlanPlaylistMix validates intent only. Preset labels follow the native UI;
// their DSP curves/beat positions are not invented here. The 35-second ceiling
// is a conservative planning guard, not a claim about Spotify's server schema.
func PlanPlaylistMix(snapshot MixSnapshot, intent MixIntent) (MixPlan, error) {
	if intent.ExpectedOrder == "" {
		return MixPlan{}, errors.New("--expected-order from mix inspect is required")
	}
	actual := mixOrderFingerprint(snapshot.PlaylistURI, snapshot.Items)
	if snapshot.OrderFingerprint != actual || intent.ExpectedOrder != actual {
		return MixPlan{}, errors.New("playlist order fingerprint changed; inspect again before planning")
	}
	if strings.TrimSpace(intent.FromUID) == "" || strings.TrimSpace(intent.ToUID) == "" || intent.FromUID == intent.ToUID {
		return MixPlan{}, errors.New("two distinct occurrence UIDs are required")
	}
	idx := -1
	seen := map[string]bool{}
	for i, row := range snapshot.Items {
		if row.UID == "" || seen[row.UID] || row.Position != i+1 {
			return MixPlan{}, errors.New("ambiguous occurrence identity or position")
		}
		seen[row.UID] = true
		if row.UID == intent.FromUID {
			idx = i
		}
	}
	if idx < 0 || idx+1 >= len(snapshot.Items) || snapshot.Items[idx+1].UID != intent.ToUID {
		return MixPlan{}, errors.New("the outgoing and incoming occurrence UIDs are not adjacent in that order")
	}
	from, to := snapshot.Items[idx], snapshot.Items[idx+1]
	if !catalogTrackURI.MatchString(from.URI) || !catalogTrackURI.MatchString(to.URI) {
		return MixPlan{}, errors.New("both occurrences must be available Spotify catalog tracks")
	}
	switch intent.Preset {
	case "auto", "none", "fade", "rise", "blend", "melt", "wave", "slam":
	default:
		return MixPlan{}, errors.New("preset must be auto, none, fade, rise, blend, melt, wave, or slam")
	}
	if intent.Duration < 0 || intent.Duration > 35*time.Second || intent.Duration%time.Millisecond != 0 {
		return MixPlan{}, errors.New("duration must be whole milliseconds between 0 and 35s (local planning limit)")
	}
	if (intent.Preset == "auto" || intent.Preset == "none") && intent.Duration != 0 {
		return MixPlan{}, errors.New("auto and none do not accept a duration override")
	}
	ms := intent.Duration.Milliseconds()
	if ms > 0 && (from.DurationMS <= 0 || to.DurationMS <= 0 || ms > int64(from.DurationMS) || ms > int64(to.DurationMS)) {
		return MixPlan{}, errors.New("duration cannot be checked or exceeds a track duration")
	}
	return MixPlan{
		Status: "planned_only", PlaylistURI: snapshot.PlaylistURI, OrderFingerprint: actual,
		From: from, To: to, PresetIntent: intent.Preset, DurationIntentMS: ms,
		Warning: "Not saved to Spotify; not a native transition recipe or an audio preview. Use the separate guarded native command only for approved lab testing.",
	}, nil
}
