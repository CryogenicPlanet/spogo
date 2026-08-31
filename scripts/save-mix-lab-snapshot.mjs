// Read-only Spotify inspection; the generated receipt stays in ignored .local/.
// Usage: SPOGO_MIX_LAB_PLAYLIST=<authorized ID> bun scripts/save-mix-lab-snapshot.mjs
import { mkdir } from "node:fs/promises";
import { fileURLToPath } from "node:url";
const root = fileURLToPath(new URL("../", import.meta.url));
const id = process.env.SPOGO_MIX_LAB_PLAYLIST;
if (!/^[A-Za-z0-9]{22}$/.test(id || "")) throw new Error("Exact locally authorized lab ID required");
const result = Bun.spawnSync([`${root}bin/spogo`, "playlist", "mix", "inspect", id, "--json"], { stdout: "pipe", stderr: "pipe" });
if (result.exitCode !== 0) throw new Error(result.stderr.toString());
const snapshot = JSON.parse(result.stdout.toString());
if (snapshot.playlist_uri !== `spotify:playlist:${id}` || !snapshot.name.startsWith("Mix Lab — CLI Test — ") || snapshot.items.length !== 2 || !snapshot.items[0].recipe_base64) throw new Error("Unexpected lab state; no saved pair recipe");
await mkdir(`${root}.local`, { recursive: true, mode: 0o700 });
await Bun.write(`${root}.local/mix-lab-saved-snapshot.json`, JSON.stringify(snapshot, null, 2) + "\n");
console.log("Saved read-only native recipe snapshot in .local/mix-lab-saved-snapshot.json");
