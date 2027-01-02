# Repeatable demo recording (`media-src/`)

Scripts that record the Groundcrew demo film, the README silent loop, the four short clips, the cover pictures, and the subtitles from a real released version of Groundcrew.

## What this folder has

| File | Purpose |
|---|---|
| `capture-linux.sh` | Runs inside isolated Docker-in-Docker containers (`hostname: demo-host`, user `dev`) to capture real terminal logs of a fresh one-command install, sandbox key/network isolation checks, official agent program versions, and a live signed upgrade while an active run continues. |
| `sample-broker.mjs` | Local loopback HTTP server that serves a real built Groundcrew portal (`dist/`) with privacy-clean sample data (`demo/export-app`, `mac-1`, `linux-1`, `Ben`, `Ada`, `Ivy`, `Zoe`, `owner@example.com`). Contains no private names, hostnames, workspaces, or credentials. |
| `stage-ui.mjs` | 1920x1080 canvas framing, terminal replay view, iPhone bezel mask, and 1280x720 cover card templates using Groundcrew's `Overpass Variable` font and color tokens. |
| `record.mjs` | Extracts and builds the portal of a given git ref (default `v0.3.1`), replays the captured real logs and real Mac Simulator video through Playwright + FFmpeg, and writes all videos, the README GIF (< 5 MB), cover PNGs, EN/ZH `.srt` subtitles, and `manifest.json`. |
| `vo-lines.json` | Voiceover scripts, English/Simplified Chinese titles and captions, and placement notes for every deliverable. |

## How to film a new version

1. **Capture real Linux terminal runs** on a machine with Docker (from the repository root):

   ```sh
   linux-run submit -C . --timeout 45m -- bash media-src/capture-linux.sh
   ```

   Save the returned `artifacts/extra/captures/` directory path as `CAPTURES_DIR`.

2. **Capture a real iPhone Simulator run** on a Mac build VM:

   ```sh
   macos-run test -C . macos/sample/plan.yml
   ```

   Save the returned `artifacts/test/` directory path as `MAC_DIR`.

3. **Optional AI voiceover** (using Groundcrew's `audio-mcp` tool, ElevenLabs):
   Generate each `vo_id` listed in `vo-lines.json` into `AUDIO_DIR/<vo_id>.mp3`. When `AUDIO_DIR` has no files, the script still renders silent videos. Always disclose in public release notes when an AI voice is used.

4. **Render all films, README loop, covers, and subtitles** for a released tag (for example `v0.4.0`):

   ```sh
   node media-src/record.mjs \
     --ref v0.4.0 \
     --captures-dir "$CAPTURES_DIR" \
     --mac-dir "$MAC_DIR" \
     --audio-dir "$AUDIO_DIR" \
     --out-dir /tmp/groundcrew-demo-out
   ```

   Pass `--only 02-readme-loop` (comma-separated IDs) to re-render only specific items.

   To render the films at the same time, start one process for each ID, each with its own `--out-dir`: a process reads all the films in its folder for `manifest.json`, and stops at a film that another process still writes. Then copy the files into one folder and run the script there with `--only none`. This writes `manifest.json` for all of them.

## The README loop

The GIF is 800 px wide and the stage is 1920 px wide, so text below 30 px on the stage is not readable in the README. The loop has its own layout for this (`mode-loop` in `stage-ui.mjs`): one title and one large panel for each scene. For a portal page, `portalArea` in `record.mjs` opens it in a narrow window and shows only one area. The loop starts with what Groundcrew does, because GitHub shows the first frame first, and it ends with the install command.

## Privacy check before publishing

Before committing outputs or sharing a draft pull request:

1. Extract contact sheets across every second of every video (`ffmpeg -vf fps=1,tile=...`) and visually inspect every frame.
2. Confirm no private person name, computer hostname, IP/LAN address, private repository, workspace ID, or email address appears anywhere.
3. Confirm each portal window has the tag `Sample data` (the portal runs on `sample-broker.mjs`), and that no text calls it a recording of real work. A Simulator is not a real device: do not write that it is.
4. Confirm all shortened waits display a `Shortened` label with the real measured duration from `captures/summary.json` and `results.json`.

## Sources and licenses of assets

- **Portal UI & SVG artwork**: Groundcrew repository (`can-can/groundcrew`, Apache-2.0).
- **Overpass Variable font**: `@fontsource-variable/overpass` (`RedHatOfficial/Overpass`, SIL Open Font License 1.1).
- **DejaVu Sans Mono**: Debian `fonts-dejavu-core` (Bitstream Vera / DejaVu Fonts License).
- **Noto Sans / Noto Sans CJK SC**: Debian `fonts-noto-core` / `fonts-noto-cjk` (SIL Open Font License 1.1).
- **Voiceover (narrated films only)**: AI voice generated with ElevenLabs via Groundcrew's built-in `audio-mcp` tool (not used in the silent README loop). No background music or paid stock assets are used.
