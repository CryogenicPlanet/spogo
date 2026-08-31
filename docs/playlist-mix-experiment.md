# Native playlist Mix experiment

This branch adds native saved-transition inspection and guarded per-pair writes.
It uses Spotify's private HTTP transport, not the public Web API, and does not
change global crossfade, playback, devices, or audio preview.

## Verified versus unverified

A private, two-track lab was tested with this sequence:

1. Enable mixed-playlist state.
2. Save a native **None** transition; read back the exact recipe bytes.
3. Save a manually specified, non-beatmatched **SimpleFade** with an 8,000ms
   overlap; read back identical bytes and a changed mix-lens revision.
4. Clear that custom override to **Auto**; verify the outgoing recipe disappears.
5. Restore the saved Fade snapshot; verify the exact original recipe returns.

Track order and base playlist revision remained unchanged. The mix overlay has
its **own revision**, which changed on saves. A stable base revision is not a
failed write. HTTP 200 alone is also not success: `applied` becomes true only
after native saved-state readback matches.

These are **persisted configuration tests, not audible tests**. No audio was
played. The manual Fade does not claim beat alignment, native automatic cue
selection, compatibility on every client, or good musical results. Computed
automatic transitions are produced by native Automix/C++ and need not appear
in the playlist GET response. `auto` means “clear custom override,” not “the CLI
has inspected or auditioned the automatic transition.”

The hardened build also passed live lab regressions: dry-run and identical
restore left the mix revision unchanged; a missing backup directory refused
the write; None and Fade restore produced exact prewrite snapshots with `0600`
permissions. A temporary third track then allowed two independent custom
transitions: changing and restoring the first left the second byte-identical.
The second override was cleared and the temporary track removed, leaving the
original two-track order and Fade intact. Spotify's desktop playlist visibly
recognized the saved transition as Fade. No preview or audio test was started.

## Scope and safety

- `mix inspect` reads saved recipes, UIDs, metadata, base and mix revisions.
- `mix plan` and `mix set --dry-run` validate intent only.
- General `mix set` writes are disabled.
- `mix native` requires local `SPOGO_MIX_LAB_PLAYLIST` and
  `SPOGO_MIX_LAB_NAME` authorization. There is **no default target**. ID, exact
  name, `Mix Lab — CLI Test — ` name prefix, private `BLOCKED` base permission,
  Spotify `canMixPlaylist`, adjacent UIDs, order fingerprint, base revision, and
  mix revision are all checked before a write. Dry run is the default; add
  `--apply` deliberately.
- Every `--apply` also requires an explicit `--backup-dir`. It must already
  exist, be owned by the current effective user, and have no group/other
  permissions (normally `0700`). Actual mutations first save the exact validated
  preflight snapshot in an exclusively created `0600` JSON file with a UTC
  timestamp and random suffix. File and directory are synced before any POST;
  filesystem failures stop the write. The receipt includes `backup_path`.
  The directory is held open while creating the file to avoid path-substitution
  races. This experimental write path currently requires Unix permission and
  directory-sync support; inspect/plan remain available elsewhere.
- After backup I/O, the CLI reinspects order, base/mix revisions, mix state,
  custom recipe bytes and private permission before sending the signal. It also
  checks every **non-target saved custom recipe** is unchanged after the write.
  Computed backend Auto baselines are not treated as saved custom overrides.
- A target with an existing custom recipe outside the safe restore subset is
  rejected before overwrite **or clear**, so the CLI cannot knowingly destroy
  a transition it cannot restore. An identical supported None/Fade/restore, or
  enabling an already-mixed playlist, returns `already_configured`,
  `verified=true`, `applied=false`: no POST and no new backup. Empty-to-empty
  `auto` remains a rejected no-op.
- Revision checks are **preflight guards, not a proven atomic compare-and-swap**
  on the mix overlay, even with the post-backup recheck. Avoid concurrent
  editing. Any uncertain delivery or
  readback failure requires a fresh inspection before deciding what to do.
  Mutations are never automatically retried or redirected.
- Recipe import supports only the observed unit-speed, non-beatmatched
  None/SimpleFade subset. It rejects malformed/duplicate/unknown fields,
  mismatched occurrence identities and URIs, unknown curve/style overrides,
  nonfinite numbers, invalid speeds and out-of-track timing. Manual Fade is
  conservatively limited to 1–35 seconds and 20% of either track.
- Private playlist/row IDs, snapshots and live receipts belong in ignored
  `.local/`, not source or public fixtures.

## Example workflow

Build this checkout without overwriting an installed `spogo`:

```sh
go build -o bin/spogo ./cmd/spogo
./bin/spogo playlist mix capabilities --json
./bin/spogo playlist mix inspect PLAYLIST_ID --json
```

Copy current revisions, order fingerprint and occurrence UIDs from `inspect`.
Locally authorize only the deliberately created private lab:

```sh
export SPOGO_MIX_LAB_PLAYLIST='YOUR_PRIVATE_LAB_ID'
export SPOGO_MIX_LAB_NAME='Mix Lab — CLI Test — YOUR_LABEL'
```

Native operation template (dry run until `--apply` is appended):

```sh
./bin/spogo playlist mix native "$SPOGO_MIX_LAB_PLAYLIST" \
  --expect-name "$SPOGO_MIX_LAB_NAME" \
  --expected-revision BASE_REVISION \
  --expected-mix-revision MIX_REVISION \
  --expected-order ORDER_FINGERPRINT \
  --from-uid OUTGOING_UID --to-uid INCOMING_UID \
  --preset fade --start-a 570040ms --start-b 0s --duration 8s --json
```

To apply, first create a private local backup directory you choose (for example,
`mkdir -m 700 .local-mix-backups`), then append
`--backup-dir .local-mix-backups --apply` to the command. Keep this directory
outside source control. There is no implicit backup destination.

The example timing is **not a recommendation for arbitrary tracks**. All three
cue/duration flags are mandatory for Fade; the CLI never guesses them. `none`
uses the native 1ms zero-cue sentinel. `auto` refuses an empty-to-empty no-op.
`restore --recipe-snapshot PATH` restores a same-playlist/same-pair inspect JSON
snapshot after schema and timing validation. Inspect again between operations:
the mix revision is expected to change.

The automatic prewrite files use the same snapshot JSON format. They are
recovery records, **not an automatic rollback transaction**: if the previous
pair had a supported nonempty custom recipe, use `restore` with that backup
after a fresh inspect; if it had no override, clear with `auto`. `enable` also
records its prior state, but this branch has no `disable` operation and cannot
restore an unmixed playlist state itself. Do not interpret a saved backup as
support for arbitrary native recipe imports or full-playlist undo.

`bun scripts/save-mix-lab-snapshot.mjs` performs read-only inspection of the
locally authorized two-track lab and writes its saved recipe snapshot into
`.local/mix-lab-saved-snapshot.json`. It does not save authentication material.

The optional `cmd/mix-lab-privacy` helper also requires explicit `--playlist`
and `--expect-name`; it defaults to a read-only dry run, and requires `--apply`
to change only the base permission to `BLOCKED`.

## Reverse-engineered protocol

Primary code evidence: Spotify's installed desktop assets, inspected read-only.
The UTF-16LE code in `v8_context_snapshot.arm64.bin` starts on odd byte alignment;
the shipped `xpui.spa` contains `dwp-panel-section.js`. Native module `97355`
defines the recipe protobuf, `78077` defines preset IDs, and the native
`setTransitionForTrack` implementation emits an item signal.

Transport:

- GET `/playlist/v2/playlist/{id}` with native decoration and mix lens.
- POST `/playlist/v2/playlist/{id}/signals` with JSON ListSignals.
- **Both** query `spotify-apply-lenses=mix` and header
  `Spotify-Apply-Lenses: mix` are required for the observed overlay path.
- JSON envelope has `baseRevision`, `emittedSignals`, `wantContentOnError`.
- `set-transition` data encodes lens identifier `mix` (protobuf field 1) and
  outgoing item UID bytes (field 3). Client payload field 1 is the base64 native
  transition recipe. Clearing sends an empty client payload.
- `mix-state` uses lens data and `PlaylistMixed { playlist_mixed: true }`.
- Saved outgoing recipe: `automix.auto_transition_recipe` format attribute.

Recipe schema used here:

| Message | Fields |
| --- | --- |
| Transition | 1 overlap; 2 preset; 3 overlap override; 4 preset-ID override; 5 beatmatch preference |
| Overlap | 1–2 UIDs; 3–5 start A/start B/duration ms; 6–7 float speeds; 8 bars; 9 beatmatched; 10–13 original/playable track URIs; 14–15 beat hashes; 16–17 float BPM; 18–19 double item speeds |
| Preset | 1 ID (None=0, SimpleFade=1); 2 type (FADE=1) |

The native UI updates explicit cue/duration fields and marks overlap overrides.
Selecting SimpleFade changes preset ID and clears optional curve overrides;
the native player resolves preset styles. This branch does not invent those
curves. Its Fade uses explicit manual cues, unit speeds, no beatmatching,
overlap/preset overrides and default AUTO beatmatch preference, matching the
editor's serialized field semantics.

Spotify documents mixed-playlist client limitations, including Spotify Connect,
in [Mixed playlists support](https://support.spotify.com/us/article/mixed-playlists/).
Re-check client support before any future audio experiment.

## Tests

```sh
TZ=UTC go test ./...
go vet ./...
```

Offline tests cover native wire fixtures/validation, adjacent occurrence identity,
duration checks, metadata enrichment, required local authorization, exact lab
guards, private permissions, healthy lenses, stale base/mix/order revisions,
dry-run no-write, HTTP-ack-not-proof, uncertain delivery no-retry, and clear/restore
round trips; three-track neighboring custom-recipe preservation and corruption;
unrestorable-target rejection; no-write identical-state operations; unique 0600
prewrite backups, private-directory enforcement and filesystem failure; and a
changed revision during the post-backup recheck. UTC avoids an unrelated existing
timezone-sensitive history test.
