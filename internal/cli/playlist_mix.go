package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/steipete/spogo/internal/app"
	"github.com/steipete/spogo/internal/spotify"
)

type PlaylistMixCmd struct {
	Native       PlaylistMixNativeCmd       `kong:"cmd,help='Experimental lab-only native signal test (enable, none, auto, restore, explicit-cue fade).'"`
	Capabilities PlaylistMixCapabilitiesCmd `kong:"cmd,help='Report exact supported and unsupported Mix capabilities (offline).'"`
	Inspect      PlaylistMixInspectCmd      `kong:"cmd,help='Read occurrence IDs/order, saved native recipes and mix lens revision.'"`
	Plan         PlaylistMixPlanCmd         `kong:"cmd,help='Validate per-pair intent only; never save or play audio.'"`
	Set          PlaylistMixSetCmd          `kong:"cmd,help='Only --dry-run is supported; native writes fail closed.'"`
}

type PlaylistMixNativeCmd struct {
	Playlist            string `arg:"" required:"" help:"Exact lab playlist ID/URI/URL."`
	ExpectName          string `required:"" help:"Exact lab playlist name."`
	ExpectedRevision    string `required:"" help:"Native revision from inspect."`
	ExpectedMixRevision string `required:"" help:"Mix lens revision from inspect (separate from playlist revision)."`
	ExpectedOrder       string `required:"" help:"Order fingerprint from inspect."`
	Preset              string `required:"" enum:"enable,none,auto,restore,fade" help:"Experimental native operation."`
	RecipeSnapshot      string `type:"path" help:"For restore only: JSON saved from mix inspect; never generates timing or DSP curves."`
	StartA              string `help:"For fade only: explicit outgoing cue e.g. 570040ms."`
	StartB              string `help:"For fade only: explicit incoming cue e.g. 0s."`
	Duration            string `help:"For fade only: explicit overlap, 1s–35s and no more than 20 percent of either track."`
	FromUID             string `help:"Outgoing occurrence UID (required except enable)."`
	ToUID               string `help:"Incoming adjacent UID (required except enable)."`
	BackupDir           string `type:"path" help:"Required with --apply: existing private directory for a durable, exclusive 0600 prewrite snapshot."`
	Apply               bool   `help:"Actually send the native signal; default is dry run."`
}

func (cmd *PlaylistMixNativeCmd) Run(ctx *app.Context) error {
	if cmd.Apply && cmd.BackupDir == "" {
		return fmt.Errorf("--backup-dir pointing to an existing private directory is required with --apply")
	}
	p, err := spotify.ParseTypedID(cmd.Playlist, "playlist")
	if err != nil {
		return err
	}
	recipe, err := cmd.restoreRecipe(p.ID)
	if err != nil {
		return err
	}
	a, b, duration, err := cmd.fadeTiming()
	if err != nil {
		return err
	}
	client, cmdCtx, err := spotifyClient(ctx)
	if err != nil {
		return err
	}
	result, err := spotify.WriteNativePlaylistMix(cmdCtx, client, spotify.NativeMixWrite{PlaylistID: p.ID, ExpectedName: cmd.ExpectName, ExpectedRevision: cmd.ExpectedRevision, ExpectedMixRevision: cmd.ExpectedMixRevision, ExpectedOrder: cmd.ExpectedOrder, FromUID: cmd.FromUID, ToUID: cmd.ToUID, Preset: cmd.Preset, RecipeBase64: recipe, StartAMS: a, StartBMS: b, DurationMS: duration, BackupDir: cmd.BackupDir, DryRun: !cmd.Apply})
	if err != nil && result.Status == "" {
		return err
	}
	lines := []string{fmt.Sprintf("Native Mix %s: status=%s applied=%v verified=%v (no audio playback)", cmd.Preset, result.Status, result.Applied, result.Verified)}
	if result.BackupPath != "" {
		lines = append(lines, "Prewrite rollback snapshot: "+result.BackupPath)
	}
	if emitErr := ctx.Output.Emit(result, lines, lines); emitErr != nil {
		return emitErr
	}
	return err
}

func (cmd *PlaylistMixNativeCmd) fadeTiming() (int64, int64, int64, error) {
	if cmd.Preset != "fade" {
		if cmd.StartA != "" || cmd.StartB != "" || cmd.Duration != "" {
			return 0, 0, 0, fmt.Errorf("cue/duration flags are only valid for fade")
		}
		return 0, 0, 0, nil
	}
	values := []int64{}
	for _, raw := range []string{cmd.StartA, cmd.StartB, cmd.Duration} {
		if raw == "" {
			return 0, 0, 0, fmt.Errorf("fade requires explicit --start-a, --start-b, and --duration; no timing is guessed")
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 || d%time.Millisecond != 0 {
			return 0, 0, 0, fmt.Errorf("fade cues and duration must be nonnegative whole milliseconds")
		}
		values = append(values, d.Milliseconds())
	}
	return values[0], values[1], values[2], nil
}

func (cmd *PlaylistMixNativeCmd) restoreRecipe(playlistID string) (string, error) {
	if cmd.Preset != "restore" {
		if cmd.RecipeSnapshot != "" {
			return "", fmt.Errorf("--recipe-snapshot is only valid with --preset restore")
		}
		return "", nil
	}
	if cmd.RecipeSnapshot == "" {
		return "", fmt.Errorf("restore requires --recipe-snapshot from mix inspect")
	}
	f, err := os.Open(cmd.RecipeSnapshot)
	if err != nil {
		return "", err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > 1<<20 {
		return "", fmt.Errorf("recipe snapshot must be a regular file no larger than 1 MiB")
	}
	var snapshot spotify.MixSnapshot
	decoder := json.NewDecoder(f)
	if err := decoder.Decode(&snapshot); err != nil {
		return "", fmt.Errorf("invalid recipe snapshot: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return "", fmt.Errorf("recipe snapshot must contain exactly one JSON document")
	}
	if snapshot.PlaylistURI != "spotify:playlist:"+playlistID || snapshot.Name != cmd.ExpectName || snapshot.OrderFingerprint != cmd.ExpectedOrder {
		return "", fmt.Errorf("recipe snapshot playlist/name/order does not match this lab")
	}
	for i, row := range snapshot.Items {
		if row.UID == cmd.FromUID && i+1 < len(snapshot.Items) && snapshot.Items[i+1].UID == cmd.ToUID && row.RecipeBase64 != "" {
			return row.RecipeBase64, nil
		}
	}
	return "", fmt.Errorf("snapshot does not contain a saved recipe for this ordered occurrence pair")
}

type PlaylistMixCapabilitiesCmd struct{}

type PlaylistMixInspectCmd struct {
	Playlist string `arg:"" required:"" help:"Playlist ID/URL/URI."`
}

type PlaylistMixPlanArgs struct {
	Playlist      string        `arg:"" required:"" help:"Playlist ID/URL/URI."`
	FromUID       string        `required:"" help:"Outgoing occurrence UID from mix inspect (not a track ID)."`
	ToUID         string        `required:"" help:"Immediately following occurrence UID from mix inspect."`
	ExpectedOrder string        `required:"" help:"Order fingerprint from mix inspect."`
	Preset        string        `required:"" enum:"auto,none,fade,rise,blend,melt,wave,slam" help:"Native UI preset label; planning intent only."`
	Duration      time.Duration `help:"Optional duration intent, e.g. 8s; no beat positions or curves are generated."`
}

type PlaylistMixPlanCmd struct{ PlaylistMixPlanArgs }

type PlaylistMixSetCmd struct {
	PlaylistMixPlanArgs
	DryRun bool `help:"Required for any supported behavior; output a plan, not a Spotify write."`
}

func (cmd *PlaylistMixCapabilitiesCmd) Run(ctx *app.Context) error {
	capabilities := spotify.PlaylistMixCapabilities()
	return ctx.Output.Emit(capabilities,
		[]string{"adjacency_inspection=true intent_planning=true native_mix_read=true native_mix_write=approved_private_lab_only audio_preview=false"},
		append([]string{"Mix: native saved-state inspection, intent planning, and guarded private-lab writes."}, capabilities.Limitations...))
}

func (cmd *PlaylistMixInspectCmd) Run(ctx *app.Context) error {
	snapshot, err := inspectMix(ctx, cmd.Playlist)
	if err != nil {
		return err
	}
	lines := []string{fmt.Sprintf("Playlist: %s", snapshot.PlaylistURI), fmt.Sprintf("Order fingerprint: %s", snapshot.OrderFingerprint), fmt.Sprintf("Native mix state: %s; base revision: %s; mix revision: %s", snapshot.NativeMixState, snapshot.NativeRevision, snapshot.MixRevision)}
	for _, item := range snapshot.Items {
		lines = append(lines, fmt.Sprintf("%d\t%s\t%s\t%s", item.Position, item.UID, item.URI, item.Name))
	}
	return ctx.Output.Emit(snapshot, lines, lines)
}

func (cmd *PlaylistMixPlanCmd) Run(ctx *app.Context) error {
	return emitMixPlan(ctx, cmd.PlaylistMixPlanArgs)
}

func (cmd *PlaylistMixSetCmd) Run(ctx *app.Context) error {
	// Deliberately before authentication or any network call. No write-shaped
	// placeholders, generic endpoint override, or global crossfade substitution.
	if !cmd.DryRun {
		return spotify.ErrNativeMixUnsupported
	}
	return emitMixPlan(ctx, cmd.PlaylistMixPlanArgs)
}

func inspectMix(ctx *app.Context, input string) (spotify.MixSnapshot, error) {
	playlist, err := spotify.ParseTypedID(input, "playlist")
	if err != nil {
		return spotify.MixSnapshot{}, err
	}
	client, cmdCtx, err := spotifyClient(ctx)
	if err != nil {
		return spotify.MixSnapshot{}, err
	}
	return spotify.InspectPlaylistMix(cmdCtx, client, playlist.ID)
}

func emitMixPlan(ctx *app.Context, args PlaylistMixPlanArgs) error {
	snapshot, err := inspectMix(ctx, args.Playlist)
	if err != nil {
		return err
	}
	plan, err := spotify.PlanPlaylistMix(snapshot, spotify.MixIntent{
		FromUID: args.FromUID, ToUID: args.ToUID, ExpectedOrder: args.ExpectedOrder,
		Preset: args.Preset, Duration: args.Duration,
	})
	if err != nil {
		return err
	}
	lines := []string{
		fmt.Sprintf("PLAN ONLY: %s → %s (%s)", plan.From.Name, plan.To.Name, plan.PresetIntent),
		plan.Warning,
	}
	return ctx.Output.Emit(plan, lines, lines)
}
