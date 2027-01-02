#!/usr/bin/env node
// Repeatable recording and assembly script for Groundcrew demo films, README
// silent loop, 4 short clips, cover pictures, and EN/ZH subtitles.
//
// Usage:
//   node media-src/record.mjs \
//     --ref v0.3.1 \
//     --captures-dir <path-to-linux-captures> \
//     --mac-dir <path-to-mac-test-artifacts> \
//     --audio-dir <path-to-vo-mp3s> \
//     --out-dir <output-folder>
//
// Re-filming a future release (e.g. v0.4.0):
//   1. Run media-src/capture-linux.sh via linux-run and macos/sample/plan.yml via macos-run.
//   2. Run `node media-src/record.mjs --ref v0.4.0 --captures-dir ... --mac-dir ...`
import { execFileSync, spawn, spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { startSampleBroker } from "./sample-broker.mjs";
import { buildBezelMaskHTML, buildCoverHTML, buildStageHTML, LOOP_PHONE_BOX, PHONE_BOX } from "./stage-ui.mjs";

const require = createRequire(import.meta.url);
const { chromium } = require("playwright-core");

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, "..");
const FPS = 24;

function parseArgs(argv) {
  const out = {
    ref: "v0.3.1",
    capturesDir: "",
    macDir: "",
    audioDir: "/tmp/demo-audio",
    outDir: "/tmp/groundcrew-demo-out",
    only: null,
    generateVoice: false,
  };
  for (let i = 2; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--ref") out.ref = argv[++i];
    else if (a === "--captures-dir") out.capturesDir = argv[++i];
    else if (a === "--mac-dir") out.macDir = argv[++i];
    else if (a === "--audio-dir") out.audioDir = argv[++i];
    else if (a === "--out-dir") out.outDir = argv[++i];
    else if (a === "--only") out.only = new Set(argv[++i].split(",").map((s) => s.trim()).filter(Boolean));
    else if (a === "--generate-voice") out.generateVoice = true;
    else throw new Error(`Unknown flag: ${a}`);
  }
  return out;
}

function ensurePortalBuilt(ref) {
  const safe = ref.replace(/[^A-Za-z0-9._-]/g, "_");
  const buildRoot = `/tmp/portal-${safe}`;
  const distDir = path.join(buildRoot, "sandbox/internal/broker/page/dist");
  if (fs.existsSync(path.join(distDir, "index.html"))) {
    console.log(`[portal] Reusing built portal for ${ref}: ${distDir}`);
    return distDir;
  }
  console.log(`[portal] Extracting and building portal from git ref ${ref}...`);
  fs.rmSync(buildRoot, { recursive: true, force: true });
  fs.mkdirSync(buildRoot, { recursive: true });
  execFileSync("sh", ["-c", `git -C "${REPO_ROOT}" archive "${ref}" portal | tar -x -C "${buildRoot}"`], { stdio: "inherit" });
  execFileSync("npm", ["ci", "--ignore-scripts", "--no-audit", "--no-fund"], { cwd: path.join(buildRoot, "portal"), stdio: "inherit" });
  execFileSync("npm", ["run", "build"], { cwd: path.join(buildRoot, "portal"), stdio: "inherit" });
  return distDir;
}

function findOverpassFontUrl(distDir, origin) {
  const assets = path.join(distDir, "assets");
  if (!fs.existsSync(assets)) return "";
  const f = fs.readdirSync(assets).find((n) => n.startsWith("overpass-latin-wght-normal") && n.endsWith(".woff2"));
  return f ? `${origin}/assets/${f}` : "";
}

function ffprobeDuration(filePath) {
  const out = execFileSync("ffprobe", ["-v", "error", "-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", filePath], { encoding: "utf8" });
  return Number(out.trim());
}

function ffprobeSize(filePath) {
  const out = execFileSync("ffprobe", ["-v", "error", "-select_streams", "v:0", "-show_entries", "stream=width,height", "-of", "csv=s=x:p=0", filePath], { encoding: "utf8" });
  return out.trim();
}

function sha256File(filePath) {
  return crypto.createHash("sha256").update(fs.readFileSync(filePath)).digest("hex");
}

function escHtml(s) {
  return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function colorizeTermLine(line) {
  const clean = line.replace(/#link=[A-Za-z0-9_-]+/g, "#link=7f4c9a12…");
  if (clean.startsWith("$ ")) {
    return `<span class="t-prompt">dev@demo-host:~$</span> <span class="t-cmd">${escHtml(clean.slice(2))}</span>`;
  }
  if (clean.startsWith("== ")) return `<span class="t-head">${escHtml(clean)}</span>`;
  if (/^http:\/\/localhost:3200/.test(clean)) return `<span class="t-link">${escHtml(clean)}</span>`;
  if (/^(The sandbox is ready\.|The new version|0 matches|PASSED |PASS |Full run of|It runs\.|Groundcrew 0\.3\.1)/.test(clean)) {
    return `<span class="t-ok">${escHtml(clean)}</span>`;
  }
  if (/^(GH_TOKEN=gc-github-proxy|GC_GH_PROXY=|1 run\(s\) are active|The state files are good)/.test(clean)) {
    return `<span class="t-warn">${escHtml(clean)}</span>`;
  }
  if (/^(ls: cannot access|curl: \(6\)|blocked by)/.test(clean)) {
    return `<span class="t-err">${escHtml(clean)}</span>`;
  }
  if (/^\[t\+/.test(clean)) {
    if (clean.includes("PASS")) return `<span class="t-ok">${escHtml(clean)}</span>`;
    return `<span class="t-dim">${escHtml(clean.slice(0, 10))}</span>${escHtml(clean.slice(10))}`;
  }
  return escHtml(clean);
}

// FFmpeg PNG frame pipe writer (deterministic 24fps, crisp H.264)
class FramePipe {
  constructor(outPath, fps = FPS) {
    this.outPath = outPath;
    this.fps = fps;
    this.frames = 0;
    this.proc = spawn(
      "ffmpeg",
      [
        "-y",
        "-loglevel", "error",
        "-f", "image2pipe",
        "-vcodec", "png",
        "-r", String(fps),
        "-i", "-",
        "-c:v", "libx264",
        "-preset", "medium",
        "-crf", "18",
        "-pix_fmt", "yuv420p",
        "-movflags", "+faststart",
        outPath,
      ],
      { stdio: ["pipe", "inherit", "inherit"] },
    );
    this.closed = new Promise((resolve, reject) => {
      this.proc.on("close", (code) => (code === 0 ? resolve() : reject(new Error(`ffmpeg exited ${code} for ${outPath}`))));
      this.proc.on("error", reject);
    });
  }
  async push(pngBuf, repeat = 1) {
    for (let i = 0; i < repeat; i++) {
      this.frames++;
      if (!this.proc.stdin.write(pngBuf)) {
        await new Promise((r) => this.proc.stdin.once("drain", r));
      }
    }
  }
  seconds() {
    return this.frames / this.fps;
  }
  async finish() {
    this.proc.stdin.end();
    await this.closed;
    return this.frames / this.fps;
  }
}

async function setBrokerState(origin, patch) {
  const res = await fetch(`${origin}/__demo/state`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(patch),
  });
  if (!res.ok) throw new Error(`__demo/state failed: ${res.status}`);
}

async function loadIframe(page, frameId, url, waitSelector = null) {
  // Append a cache-busting query before the hash so React Query always fetches
  // fresh scenario data when the same route reloads with a new broker state.
  const u = new URL(url);
  u.searchParams.set("_t", String(Date.now()));
  const freshUrl = u.toString();
  await page.evaluate(
    ({ id, target }) =>
      new Promise((resolve) => {
        const f = document.getElementById(id);
        const done = () => {
          f.removeEventListener("load", done);
          resolve();
        };
        f.addEventListener("load", done, { once: true });
        f.src = target;
      }),
    { id: frameId, target: freshUrl },
  );
  const frame = page.frameLocator(`#${frameId}`);
  if (waitSelector) {
    await frame.locator(waitSelector).first().waitFor({ state: "visible", timeout: 15000 });
  } else {
    await frame.locator("h1").first().waitFor({ state: "visible", timeout: 15000 }).catch(() => {});
  }
  await page.waitForTimeout(350);
  return frame;
}

async function holdFrames(page, pipe, seconds) {
  const n = Math.max(1, Math.round(seconds * FPS));
  const buf = await page.screenshot({ type: "png" });
  await pipe.push(buf, n);
  return buf;
}

async function animateCursorMove(page, pipe, from, to, durationSec = 0.55) {
  const steps = Math.max(4, Math.round(durationSec * FPS));
  for (let i = 1; i <= steps; i++) {
    const t = i / steps;
    const ease = t < 0.5 ? 2 * t * t : 1 - (-2 * t + 2) ** 2 / 2;
    const x = from[0] + (to[0] - from[0]) * ease;
    const y = from[1] + (to[1] - from[1]) * ease;
    await page.evaluate(([cx, cy]) => window.stageAPI.setCursor(cx, cy, true, 0), [x, y]);
    await pipe.push(await page.screenshot({ type: "png" }), 1);
  }
}

async function animateCursorClick(page, pipe, pos, onClickFn = null) {
  for (let i = 1; i <= 6; i++) {
    const r = i / 6;
    await page.evaluate(([cx, cy, rp]) => window.stageAPI.setCursor(cx, cy, true, rp), [pos[0], pos[1], r]);
    if (i === 2 && onClickFn) await onClickFn();
    await pipe.push(await page.screenshot({ type: "png" }), 1);
  }
  await page.evaluate(([cx, cy]) => window.stageAPI.setCursor(cx, cy, true, 0), pos);
}

async function animateTerminalLines(page, pipe, targetId, titleId, title, lines, totalSec) {
  const perLine = Math.max(0.18, (totalSec * 0.72) / Math.max(1, lines.length));
  const shown = [];
  let used = 0;
  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i];
    if (raw.startsWith("$ ") && i === 0) {
      // Type the first command smoothly in 6 chunks
      const cmd = raw.slice(2);
      const chunks = 8;
      for (let c = 1; c <= chunks; c++) {
        const part = `$ ${cmd.slice(0, Math.ceil((cmd.length * c) / chunks))}`;
        const html = [colorizeTermLine(part) + `<span class="t-cursor"></span>`];
        await page.evaluate(({ tid, lid, t, h }) => window.stageAPI.setTerminal(tid, lid, t, h), { tid: targetId, lid: titleId, t: title, h: html });
        const fCount = 2;
        await pipe.push(await page.screenshot({ type: "png" }), fCount);
        used += fCount / FPS;
      }
      shown.push(colorizeTermLine(raw));
    } else {
      shown.push(colorizeTermLine(raw));
      const html = [...shown];
      await page.evaluate(({ tid, lid, t, h }) => window.stageAPI.setTerminal(tid, lid, t, h), { tid: targetId, lid: titleId, t: title, h: html });
      const fCount = Math.max(2, Math.round(perLine * FPS));
      await pipe.push(await page.screenshot({ type: "png" }), fCount);
      used += fCount / FPS;
    }
  }
  const rem = Math.max(0.4, totalSec - used);
  return await holdFrames(page, pipe, rem);
}

// Overlay trimmed real Mac iPhone Simulator video + transparent bezel onto a rendered video
function overlayPhoneVideo({ baseVideo, phoneVideo, bezelPng, outVideo, startSec, endSec, box = PHONE_BOX }) {
  const phoneDur = ffprobeDuration(phoneVideo);
  const segDur = endSec - startSec;
  // Hold the last frame ("Tapped 1") generously so the screen never flashes black before cut
  const tpadDur = Math.max(2.0, segDur - phoneDur + 3.0);
  // Overlay starts 1 frame early (max 0) so GIF fps resampling never catches a black boundary frame.
  const enStart = Math.max(0, startSec - 0.04);
  const filter = [
    `[1:v]scale=${box.w}:${box.h}:flags=lanczos,fps=${FPS},tpad=stop_mode=clone:stop_duration=${tpadDur.toFixed(2)},setpts=PTS-STARTPTS+${enStart.toFixed(3)}/TB[ph]`,
    `[0:v][ph]overlay=${box.x}:${box.y}:enable='between(t,${enStart.toFixed(3)},${endSec.toFixed(3)})':eof_action=pass[withph]`,
    `[withph][2:v]overlay=0:0:enable='between(t,${enStart.toFixed(3)},${endSec.toFixed(3)})'[vout]`,
  ].join(";");
  execFileSync(
    "ffmpeg",
    [
      "-y",
      "-loglevel", "error",
      "-i", baseVideo,
      "-i", phoneVideo,
      "-i", bezelPng,
      "-filter_complex", filter,
      "-map", "[vout]",
      "-c:v", "libx264",
      "-preset", "medium",
      "-crf", "18",
      "-pix_fmt", "yuv420p",
      "-movflags", "+faststart",
      outVideo,
    ],
    { stdio: "inherit" },
  );
}

// Mux timed voiceover MP3 segments onto a video track
function muxVoiceovers({ videoPath, clips, outPath }) {
  if (!clips.length) {
    fs.copyFileSync(videoPath, outPath);
    return;
  }
  const args = ["-y", "-loglevel", "error", "-i", videoPath];
  const filterParts = [];
  const labels = [];
  clips.forEach((c, idx) => {
    args.push("-i", c.file);
    const delayMs = Math.max(0, Math.round(c.at * 1000));
    const lbl = `a${idx}`;
    filterParts.push(`[${idx + 1}:a]aresample=44100,adelay=${delayMs}|${delayMs},volume=1.05[${lbl}]`);
    labels.push(`[${lbl}]`);
  });
  const mix =
    labels.length === 1
      ? `${filterParts[0]};${labels[0]}apad[aout]`
      : `${filterParts.join(";")};${labels.join("")}amix=inputs=${labels.length}:normalize=0:dropout_transition=0,apad[aout]`;

  args.push(
    "-filter_complex", mix,
    "-map", "0:v:0",
    "-map", "[aout]",
    "-c:v", "copy",
    "-c:a", "aac",
    "-b:a", "160k",
    "-shortest",
    "-movflags", "+faststart",
    outPath,
  );
  execFileSync("ffmpeg", args, { stdio: "inherit" });
}

function fmtSrtTime(sec) {
  const ms = Math.round(sec * 1000);
  const h = Math.floor(ms / 3600000);
  const m = Math.floor((ms % 3600000) / 60000);
  const s = Math.floor((ms % 60000) / 1000);
  const r = ms % 1000;
  return `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")},${String(r).padStart(3, "0")}`;
}

function writeSrt(filePath, cues) {
  const body = cues.map((c, i) => `${i + 1}\n${fmtSrtTime(c.start)} --> ${fmtSrtTime(c.end)}\n${c.text}\n`).join("\n");
  fs.writeFileSync(filePath, body, "utf8");
}

function loadRealCaptures(capturesDir) {
  const readClean = (name) => {
    const p = path.join(capturesDir, name);
    if (!fs.existsSync(p)) return [];
    return fs
      .readFileSync(p, "utf8")
      .split(/\r?\n/)
      .filter((l) => l && !l.startsWith("[exit "))
      .map((l) => l.replace(/^\[[ 0-9.]+s\] /, ""));
  };
  const summaryPath = path.join(capturesDir, "summary.json");
  const summary = fs.existsSync(summaryPath) ? JSON.parse(fs.readFileSync(summaryPath, "utf8")) : {
    install_v0_3_1_command_s: 293,
    install_v0_3_1_ready_s: 302,
    update_0_3_0_to_0_3_1_s: 232,
  };
  return {
    summary,
    installLines: readClean("01-install-v0.3.1.log"),
    infoLines: readClean("01b-info-v0.3.1.log"),
    programsLines: readClean("01c-programs-v0.3.1.log"),
    keysLines: readClean("02-sandbox-keys.log"),
    beforeUpd: readClean("03b-before-update.log"),
    updLines: readClean("03c-update-0.3.0-to-0.3.1.log"),
    afterUpd: readClean("03d-after-update.log"),
  };
}

function pickKeyLines(rawLines, keepPredicates) {
  return rawLines.filter((l) => keepPredicates.some((p) => (typeof p === "string" ? l.includes(p) : p.test(l))));
}

async function main() {
  const opts = parseArgs(process.argv);
  const voMeta = JSON.parse(fs.readFileSync(path.join(__dirname, "vo-lines.json"), "utf8"));
  fs.mkdirSync(opts.outDir, { recursive: true });
  fs.mkdirSync(path.join(opts.outDir, "covers"), { recursive: true });
  fs.mkdirSync(path.join(opts.outDir, "subtitles"), { recursive: true });
  const workTmp = fs.mkdtempSync(path.join(os.tmpdir(), "gc-demo-render-"));

  // Locate real Mac test artifacts
  const macVideoSrc = path.join(opts.macDir, "videos/iphone-macos-sample-maestro-check.mp4");
  const macShotSrc = path.join(opts.macDir, "shots/iphone-macos-sample-maestro-check-tapped.jpg");
  if (!fs.existsSync(macVideoSrc) || !fs.existsSync(macShotSrc)) {
    throw new Error(`Missing real Mac artifacts in ${opts.macDir}`);
  }
  const macShotDataUrl = `data:image/jpeg;base64,${fs.readFileSync(macShotSrc).toString("base64")}`;

  // Trim real iPhone Simulator video cleanly to launch -> "Not tapped" -> tap -> "Tapped 1" (10.6s..17.3s)
  const phoneTrim = path.join(workTmp, "phone-trim.mp4");
  execFileSync(
    "ffmpeg",
    [
      "-y", "-loglevel", "error",
      "-ss", "10.6", "-i", macVideoSrc,
      "-t", "6.7",
      "-c:v", "libx264", "-preset", "fast", "-crf", "16", "-pix_fmt", "yuv420p", "-an",
      phoneTrim,
    ],
    { stdio: "inherit" },
  );

  // Load real Linux captures
  const caps = loadRealCaptures(opts.capturesDir);

  // Curated verbatim lines from real Linux v0.3.1 captures
  const installDisplay = [
    "$ curl -fsSL https://ez2.dev/groundcrew/install.sh | sh",
    ...pickKeyLines(caps.installLines, [
      "Groundcrew 0.3.1 downloads.",
      "Docker answers",
      "== 1/4 Settings ==",
      "== 2/4 Images ==",
      "The services download: 100%",
      "== 3/4 Services ==",
      "== 4/4 Portal link ==",
      "Groundcrew runs. Open this link",
      "http://localhost:3200/#link=",
      "== The sandbox",
      "The sandbox downloads: 100%",
      "The programs go into the sandbox.",
      "The sandbox is ready.",
    ]),
  ];

  // Slice captured sandbox keys log strictly AFTER sandbox_container= so only
  // the real stdout lines inside the sandbox appear (no shell script preamble).
  const keysIdx = caps.keysLines.findIndex((l) => l.startsWith("sandbox_container="));
  const keysBody = keysIdx >= 0 ? caps.keysLines.slice(keysIdx + 1) : caps.keysLines;
  const sandboxKeysDisplay = [
    "$ env | grep -E '^(GH_TOKEN|GC_GH_PROXY)='",
    ...pickKeyLines(keysBody, [/^GC_GH_PROXY=/, /^GH_TOKEN=gc-github-proxy/]),
    "$ git config --get http.https://github.com/.proxy",
    ...pickKeyLines(keysBody, [/^http:\/\/x:<run-token>@/]),
    "$ grep -r ghp_demo_dummy_token /home/sandbox /work /tmp",
    ...pickKeyLines(keysBody, [/^0 matches/]),
    "$ ls /var/run/docker.sock /run/secrets",
    ...pickKeyLines(keysBody, [/^ls: cannot access '\/var\/run\/docker\.sock'/, /^ls: cannot access '\/run\/secrets'/]),
    "$ curl -sS --max-time 3 https://example.com",
    ...pickKeyLines(keysBody, [/^curl: \(6\) Could not resolve host/, /^blocked by deny-by-default/]),
  ];

  const macLogDisplay = [
    "$ macos-run test macos/sample/plan.yml",
    "[t+    0s] PLAN macos/sample/plan.yml: 2 tests on iphone; place 1 in this VM",
    "[t+    0s] iphone is iPhone 17, iOS 27.2 (Simulator gc-iphone-1)",
    "[t+    0s] PASSED prepare (0 s)",
    "[t+   11s] gc-iphone-1 started in 12s, with 132 background services off",
    "[t+   34s] PASSED build (34 s)",
    "[t+   72s] PASS    iphone  CheckUITests/CheckUITests/testTapChangesTheText (11 s)",
    "[t+   92s] PASS    iphone  macos/sample/maestro/check.yaml (18 s)",
    "Full run of macos/sample/plan.yml: 2 passed, 0 failed, 0 not run.",
  ];

  const updateDisplay = [
    "$ groundcrew update",
    ...pickKeyLines(caps.updLines, [
      "The newest version is 0.3.1",
      "== 1/4 New version",
      "The services download: 100%",
      "The sandbox downloads: 100%",
      "== 2/4 Checks ==",
      "The state files are good",
      "1 run(s) are active.",
      "== 3/4 Start",
      "== 4/4 Result ==",
      "The new version (0.3.1) runs.",
    ]),
  ];

  const programsDisplay = [
    "$ # Official programs verified in groundcrew-sandbox (v0.3.1)",
    ...caps.programsLines.filter((l) => /^(claude|codex|agy|grok):/.test(l)),
  ];

  // Build real portal for requested git ref (default v0.3.1)
  const portalDir = ensurePortalBuilt(opts.ref);
  const broker = await startSampleBroker({ portalDir, macVideoPath: phoneTrim });
  const fontUrl = findOverpassFontUrl(portalDir, broker.origin);

  const browser = await chromium.launch({
    executablePath: "/usr/bin/chromium",
    args: ["--no-sandbox", "--disable-dev-shm-usage"],
  });

  // Render transparent rounded bezel mask PNG once for FFmpeg compositing
  const bezelPng = path.join(workTmp, "bezel-mask.png");
  const loopBezelPng = path.join(workTmp, "bezel-mask-loop.png");
  for (const [file, box] of [[bezelPng, PHONE_BOX], [loopBezelPng, LOOP_PHONE_BOX]]) {
    const bp = await browser.newPage({ viewport: { width: 1920, height: 1080 } });
    await bp.setContent(buildBezelMaskHTML(box));
    await bp.screenshot({ path: file, omitBackground: true });
    await bp.close();
  }

  const page = await browser.newPage({ viewport: { width: 1920, height: 1080 } });
  const stageErrors = [];
  page.on("pageerror", (e) => stageErrors.push(e.message));
  await page.setContent(buildStageHTML({ portalOrigin: broker.origin, fontUrl, macShotDataUrl }));
  await page.waitForTimeout(500);

  const shouldRun = (id) => !opts.only || opts.only.has(id);
  const coverFrames = {};
  const voFile = (id) => path.join(opts.audioDir, `${id}.mp3`);
  const voDur = (id) => (fs.existsSync(voFile(id)) ? ffprobeDuration(voFile(id)) : 8.0);

  // =========================================================================
  // 1. FULL DEMO FILM: 01-demo-full.mp4 (~78s, 16:9, 1920x1080)
  // =========================================================================
  if (shouldRun("01-demo-full")) {
    console.log("[render] 01-demo-full.mp4 ...");
    const rawPath = path.join(workTmp, "01-demo-full-raw.mp4");
    const withPhonePath = path.join(workTmp, "01-demo-full-phone.mp4");
    const outPath = path.join(opts.outDir, "01-demo-full.mp4");
    const pipe = new FramePipe(rawPath, FPS);
    const voClips = [];
    const srtEn = [];
    const srtZh = [];
    const item = voMeta.items.find((x) => x.id === "01-demo-full");
    await page.evaluate(() => {
      window.stageAPI.setLoopMode(false);
      window.stageAPI.setCallout("");
      window.stageAPI.setCursor(960, 540, false, 0);
    });

    // Scene 1: 3-second hook on real v0.3.1 Now page (4 agents working side by side)
    {
      const sc = item.scenes[0];
      const dur = Math.max(10.0, voDur(sc.vo_id) + 0.9);
      const t0 = pipe.seconds();
      voClips.push({ file: voFile(sc.vo_id), at: t0 + 0.25 });
      srtEn.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.text });
      srtZh.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.zh });

      await setBrokerState(broker.origin, { scenario: "now-four", version: "0.3.1" });
      await page.evaluate(({ sub }) => {
        window.stageAPI.setMode("portal");
        window.stageAPI.setUrl("portal-url", "http://localhost:3200/#now");
        window.stageAPI.setHud({
          pill: "Groundcrew",
          headline: "Connect your coding agents to everything they need. Set it up once, and just use it.",
          shortened: "",
          version: "v0.3.1 · Apache-2.0",
        });
        window.stageAPI.setSubtitle(sub);
      }, { sub: sc.text });
      await loadIframe(page, "frame-full", `${broker.origin}/#now`, ".apron");
      const snap = await holdFrames(page, pipe, 4.0);
      coverFrames["01-demo-full"] = snap;
      await animateCursorMove(page, pipe, [1200, 620], [185, 195], 0.7);
      await holdFrames(page, pipe, Math.max(0.5, dur - (pipe.seconds() - t0)));
    }

    // Scene 2: One-command real v0.3.1 install
    {
      const sc = item.scenes[1];
      const dur = Math.max(10.0, voDur(sc.vo_id) + 1.0);
      const t0 = pipe.seconds();
      voClips.push({ file: voFile(sc.vo_id), at: t0 + 0.25 });
      srtEn.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.text });
      srtZh.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.zh });

      await page.evaluate(({ sub }) => {
        window.stageAPI.setCursor(0, 0, false, 0);
        window.stageAPI.setMode("terminal");
        window.stageAPI.setHud({
          pill: "1 · Install",
          headline: "One command installs Groundcrew on your own computer",
          shortened: "Shortened · Real run: 71s to portal, 4m 53s ready",
          version: "v0.3.1",
        });
        window.stageAPI.setSubtitle(sub);
      }, { sub: sc.text });
      await animateTerminalLines(page, pipe, "term-pre", "term-title", "dev@demo-host — Real v0.3.1 install capture", installDisplay, dur);
    }

    // Scene 3: Connect official coding agent subscriptions in real v0.3.1 onboarding
    {
      const sc = item.scenes[2];
      const dur = Math.max(12.2, voDur(sc.vo_id) + 0.9);
      const t0 = pipe.seconds();
      voClips.push({ file: voFile(sc.vo_id), at: t0 + 0.25 });
      srtEn.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.text });
      srtZh.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.zh });

      await setBrokerState(broker.origin, { scenario: "onboarding-program", version: "0.3.1" });
      await page.evaluate(({ sub }) => {
        window.stageAPI.setMode("portal");
        window.stageAPI.setUrl("portal-url", "http://localhost:3200/#onboarding/program");
        window.stageAPI.setHud({
          pill: "2 · Sign in",
          headline: "Connect the official coding agent subscriptions you already pay for",
          shortened: "",
          version: "v0.3.1",
        });
        window.stageAPI.setSubtitle(sub);
      }, { sub: sc.text });
      await loadIframe(page, "frame-full", `${broker.origin}/#onboarding/program`, "#onb-pick-claude");
      await holdFrames(page, pipe, 3.0);
      await animateCursorMove(page, pipe, [960, 560], [295, 585], 0.65);
      await animateCursorClick(page, pipe, [295, 585], async () => {
        await setBrokerState(broker.origin, { scenario: "onboarding-signin", version: "0.3.1" });
      });
      await page.evaluate(() => window.stageAPI.setUrl("portal-url", "http://localhost:3200/#onboarding/signin/claude"));
      await loadIframe(page, "frame-full", `${broker.origin}/#onboarding/signin/claude`, "#onboarding h1");
      await holdFrames(page, pipe, 3.0);

      // Step into GitHub repository connection screen ("The broker keeps the token")
      await setBrokerState(broker.origin, { scenario: "onboarding-github", version: "0.3.1" });
      await page.evaluate(() => {
        window.stageAPI.setCursor(0, 0, false, 0);
        window.stageAPI.setUrl("portal-url", "http://localhost:3200/#onboarding/github");
      });
      await loadIframe(page, "frame-full", `${broker.origin}/#onboarding/github`, "#onboarding h1");
      await holdFrames(page, pipe, Math.max(2.0, dur - (pipe.seconds() - t0)));
    }

    // Scene 4: Give an issue -> isolated sandbox + tools with keys kept out
    {
      const sc = item.scenes[3];
      const dur = Math.max(12.5, voDur(sc.vo_id) + 0.9);
      const t0 = pipe.seconds();
      voClips.push({ file: voFile(sc.vo_id), at: t0 + 0.25 });
      srtEn.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.text });
      srtZh.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.zh });

      await setBrokerState(broker.origin, { scenario: "now-four", version: "0.3.1" });
      await page.evaluate(({ sub }) => {
        window.stageAPI.setMode("portal");
        window.stageAPI.setUrl("portal-url", "http://localhost:3200/#now");
        window.stageAPI.setHud({
          pill: "3 · Sandbox & Tools",
          headline: "Give a task — isolated Docker sandbox with broker-held keys",
          shortened: "",
          version: "v0.3.1",
        });
        window.stageAPI.setSubtitle(sub);
      }, { sub: sc.text });
      const fr = await loadIframe(page, "frame-full", `${broker.origin}/#now`, "#new-task");
      await holdFrames(page, pipe, 0.8);
      await animateCursorMove(page, pipe, [720, 480], [175, 198], 0.5);
      await animateCursorClick(page, pipe, [175, 198], async () => {
        await fr.locator("#new-task").click();
      });
      await fr.locator("#task-prompt").waitFor({ state: "visible", timeout: 5000 });
      await page.waitForTimeout(150);
      await fr.locator("#task-prompt").fill("Fix the export button layout and run the iOS UI test");
      await fr.locator("#task-repo").fill("demo/export-app").catch(() => {});
      await page.waitForTimeout(150);
      await holdFrames(page, pipe, 2.2);

      // Switch to split view: Tools + Calls (403 Refused) on left, real v0.3.1 sandbox keys check on right
      await page.evaluate(() => {
        window.stageAPI.setCursor(0, 0, false, 0);
        window.stageAPI.setMode("split");
        window.stageAPI.setUrl("split-url", "http://localhost:3200/#calls");
        window.stageAPI.setProof("", "Honest boundary: model sign-in stays in the run sandbox; GitHub & connector keys stay out (docs/threat-model.md).");
      });
      await loadIframe(page, "frame-split", `${broker.origin}/#calls`, ".calls li");
      await animateTerminalLines(
        page,
        pipe,
        "split-term-pre",
        "split-term-title",
        "Inside real v0.3.1 sandbox (container 1e955d070018)",
        sandboxKeysDisplay,
        Math.max(4.5, dur - (pipe.seconds() - t0)),
      );
    }

    // Scene 5: Real test plan runs on Mac build VM + REAL iPhone Simulator video
    let phoneStart = 0;
    let phoneEnd = 0;
    {
      const sc = item.scenes[4];
      const dur = Math.max(12.6, voDur(sc.vo_id) + 1.0);
      const t0 = pipe.seconds();
      phoneStart = t0;
      voClips.push({ file: voFile(sc.vo_id), at: t0 + 0.25 });
      srtEn.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.text });
      srtZh.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.zh });

      await setBrokerState(broker.origin, { scenario: "machines-running", version: "0.3.1" });
      await page.evaluate(({ sub }) => {
        window.stageAPI.setMode("mac");
        window.stageAPI.setHud({
          pill: "4 · Mac Test Plan",
          headline: "Real Xcode, XCUITest & Maestro tests on your Mac build VM",
          shortened: "Shortened · Real Mac build VM: 92s total",
          version: "v0.3.1",
        });
        window.stageAPI.setSubtitle(sub);
      }, { sub: sc.text });
      await loadIframe(page, "frame-mac", `${broker.origin}/#machines`, "#page h1");
      await animateTerminalLines(
        page,
        pipe,
        "mac-log-pre",
        null,
        undefined,
        macLogDisplay,
        dur,
      );
      phoneEnd = pipe.seconds();
    }

    // Scene 6: Pull request & visual screenshots come back
    {
      const sc = item.scenes[5];
      const dur = Math.max(9.8, voDur(sc.vo_id) + 0.9);
      const t0 = pipe.seconds();
      voClips.push({ file: voFile(sc.vo_id), at: t0 + 0.25 });
      srtEn.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.text });
      srtZh.push({ start: t0 + 0.25, end: t0 + 0.25 + voDur(sc.vo_id), text: sc.zh });

      await setBrokerState(broker.origin, { scenario: "now-four", version: "0.3.1" });
      await page.evaluate(({ sub }) => {
        window.stageAPI.setMode("pr");
        window.stageAPI.setHud({
          pill: "5 · PR & Evidence",
          headline: "Pull request, real test screenshots, video & live artifacts return",
          shortened: "",
          version: "v0.3.1",
        });
        window.stageAPI.setSubtitle(sub);
      }, { sub: sc.text });
      await loadIframe(page, "frame-pr", `${broker.origin}/#tasks/multica/${broker.wsId}/${broker.issueId}`, ".turn .say");
      await holdFrames(page, pipe, dur);
    }

    // Scene 7: Clean Outro CTA
    {
      const sc = item.scenes[6];
      const dur = Math.max(7.6, voDur(sc.vo_id) + 1.0);
      const t0 = pipe.seconds();
      voClips.push({ file: voFile(sc.vo_id), at: t0 + 0.2 });
      srtEn.push({ start: t0 + 0.2, end: t0 + 0.2 + voDur(sc.vo_id), text: sc.text });
      srtZh.push({ start: t0 + 0.2, end: t0 + 0.2 + voDur(sc.vo_id), text: sc.zh });

      await page.evaluate(({ sub }) => {
        window.stageAPI.setMode("outro");
        window.stageAPI.setHud({
          pill: "Groundcrew",
          headline: "Open source · Self-hosted · Bring your existing coding subscriptions",
          shortened: "",
          version: "v0.3.1",
        });
        window.stageAPI.setSubtitle(sub);
      }, { sub: sc.text });
      await holdFrames(page, pipe, dur);
    }

    await pipe.finish();
    overlayPhoneVideo({
      baseVideo: rawPath,
      phoneVideo: phoneTrim,
      bezelPng,
      outVideo: withPhonePath,
      startSec: phoneStart,
      endSec: phoneEnd,
    });
    muxVoiceovers({ videoPath: withPhonePath, clips: voClips, outPath });
    writeSrt(path.join(opts.outDir, "subtitles/01-demo-full.en.srt"), srtEn);
    writeSrt(path.join(opts.outDir, "subtitles/01-demo-full.zh.srt"), srtZh);
    console.log(`[done] 01-demo-full.mp4 -> ${ffprobeDuration(outPath).toFixed(2)}s`);
  }

  // =========================================================================
  // 2. SILENT README & WEBSITE LOOP: 02-readme-loop.gif + .mp4 (19s, <=5MB)
  // One title and one large panel for each scene, readable at 800 px.
  // =========================================================================
  if (shouldRun("02-readme-loop")) {
    console.log("[render] 02-readme-loop (mp4 + gif) ...");
    const rawPath = path.join(workTmp, "02-loop-raw.mp4");
    const withPhonePath = path.join(workTmp, "02-loop-phone.mp4");
    const mp4Out = path.join(opts.outDir, "02-readme-loop.mp4");
    const gifOut = path.join(opts.outDir, "02-readme-loop.gif");
    const pipe = new FramePipe(rawPath, FPS);
    const scene = (o) => page.evaluate((x) => window.stageAPI.setLoopScene(x), o);
    const term = (lines) => page.evaluate((x) => window.stageAPI.setLoopTerm(x), lines);
    const termLine = (l) => {
      const html = l.startsWith("$ ") ? `<span class="t-prompt">$</span> <span class="t-cmd">${escHtml(l.slice(2))}</span>` : colorizeTermLine(l);
      return `<div>${html}</div>`;
    };
    // Load a portal page in a window of this width, then show only the area of one element.
    const portalArea = async (route, waitSelector, width, area) => {
      await page.evaluate((w) => window.stageAPI.setLoopFrameSize(w, 900), width);
      const frame = await loadIframe(page, "frame-loop", `${broker.origin}/#${route}`, waitSelector);
      const box = await frame.locator(area.selector).first().evaluate((el) => {
        const r = el.getBoundingClientRect();
        return { x: r.x, y: r.y, w: r.width };
      });
      const pad = area.pad || 0;
      await page.evaluate((c) => window.stageAPI.setLoopClip(c), { x: box.x - pad, y: box.y - (area.padTop || 0), w: box.w + 2 * pad });
      await page.waitForTimeout(150);
    };

    await page.evaluate(() => {
      window.stageAPI.setLoopMode(true);
      window.stageAPI.setMode("loop");
      window.stageAPI.setSubtitle("");
      window.stageAPI.setCursor(0, 0, false, 0);
    });
    await setBrokerState(broker.origin, { scenario: "now-four", version: "0.3.1" });

    // Scene 1 (3.4s): what Groundcrew does, and four agents at work
    await scene({
      title: "Groundcrew connects your coding agents\nto everything they need",
      label: "Claude Code · Codex · Antigravity · Grok",
      tag: "Sample data",
      view: "portal",
    });
    await portalArea("now", ".apron .stand", 1370, { selector: ".apron .ground", pad: -6, padTop: -6 });
    coverFrames["02-readme-loop"] = await holdFrames(page, pipe, 3.4);

    // Scene 2 (3.1s): the real sandbox
    await scene({
      title: "Each task runs in its own sandbox.\nGitHub and tool keys stay outside.",
      label: "Inside a Groundcrew sandbox",
      tag: "Real recording · v0.3.1",
      real: true,
      view: "term",
    });
    await term(sandboxKeysDisplay.filter((l) => !/^(http:\/\/x:|\$ git config )/.test(l)).map(termLine));
    await holdFrames(page, pipe, 3.1);

    // Scene 3 (2.8s): the tools
    await scene({
      title: "Connect your tools once.\nChoose which agents can use them.",
      label: "Tools",
      tag: "Sample data",
      view: "portal",
    });
    await portalArea("tools", ".tool", 1000, { selector: ".tool", pad: 14, padTop: 4 });
    await holdFrames(page, pipe, 2.8);

    // Scene 4 (3.5s): real iPhone Simulator test on a Mac
    const phStart = pipe.seconds();
    await scene({
      title: "Agents test your app\nin an iPhone Simulator on your Mac",
      label: "Mac build VM",
      tag: "Shortened · Real Mac build VM: 92s total",
      real: true,
      view: "term",
      termClass: "phone",
      phone: true,
    });
    await term(macLogDisplay.filter((l) => !/ PLAN | PASSED prepare /.test(l)).map(termLine));
    await holdFrames(page, pipe, 3.5);
    const phEnd = pipe.seconds();

    // Scene 5 (2.8s): the pull request
    await scene({
      title: "You get a pull request\nwith test results and screenshots",
      label: "demo/export-app · Pull Request #12",
      tag: "Sample data",
      view: "pr",
    });
    await holdFrames(page, pipe, 2.8);

    // Scene 6 (3.4s): the install command, so that the loop ends with the thing to do
    await scene({
      title: "Install it with one command.\nDocker is the only requirement.",
      label: "github.com/can-can/groundcrew",
      tag: "Shortened · Real run: 71s to portal, 4m 53s ready",
      real: true,
      view: "term",
      termClass: "install",
    });
    const [installCmd, ...installOut] = installDisplay;
    const installLines = [
      `<div class="loop-cmd">${escHtml(installCmd.slice(2))}</div>`,
      ...pickKeyLines(installOut, [
        "Groundcrew 0.3.1 downloads.",
        "The services download: 100%",
        "Groundcrew runs. Open this link",
        "http://localhost:3200/#link=",
        "The programs go into the sandbox.",
        "The sandbox is ready.",
      ]).map(termLine),
    ];
    for (let n = 1; n < installLines.length; n++) {
      await term(installLines.map((l, i) => (i <= n ? l : l.replace("<div", '<div style="visibility:hidden"'))));
      await holdFrames(page, pipe, 0.2);
    }
    await holdFrames(page, pipe, 3.4 - 0.2 * (installLines.length - 1));

    await pipe.finish();
    // A slice of the real Simulator film that starts shortly before the tap
    const phoneTapTrim = path.join(workTmp, "phone-tap-trim.mp4");
    execFileSync(
      "ffmpeg",
      [
        "-y", "-loglevel", "error",
        "-ss", "12.5", "-i", macVideoSrc,
        "-t", "4.0",
        "-c:v", "libx264", "-preset", "fast", "-crf", "16", "-pix_fmt", "yuv420p", "-an",
        phoneTapTrim,
      ],
      { stdio: "inherit" },
    );
    overlayPhoneVideo({
      baseVideo: rawPath,
      phoneVideo: phoneTapTrim,
      bezelPng: loopBezelPng,
      outVideo: withPhonePath,
      startSec: phStart,
      endSec: phEnd,
      box: LOOP_PHONE_BOX,
    });

    // Export 1280x720 silent MP4 (well under 5 MB)
    execFileSync(
      "ffmpeg",
      [
        "-y", "-loglevel", "error",
        "-i", withPhonePath,
        "-vf", "scale=1280:720:flags=lanczos",
        "-c:v", "libx264", "-preset", "slow", "-crf", "22", "-pix_fmt", "yuv420p", "-an", "-movflags", "+faststart",
        mp4Out,
      ],
      { stdio: "inherit" },
    );

    // Export crisp 800x450 silent GIF (2-pass palette, <= 5 MB, super sharp at 800px)
    const pal = path.join(workTmp, "loop-palette.png");
    execFileSync(
      "ffmpeg",
      [
        "-y", "-loglevel", "error",
        "-i", withPhonePath,
        "-vf", "fps=10,scale=800:450:flags=lanczos,palettegen=max_colors=192:stats_mode=diff",
        pal,
      ],
      { stdio: "inherit" },
    );
    execFileSync(
      "ffmpeg",
      [
        "-y", "-loglevel", "error",
        "-i", withPhonePath,
        "-i", pal,
        "-lavfi", "fps=10,scale=800:450:flags=lanczos[x];[x][1:v]paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle",
        "-loop", "0",
        gifOut,
      ],
      { stdio: "inherit" },
    );
    console.log(`[done] 02-readme-loop.mp4 (${(fs.statSync(mp4Out).size / 1e6).toFixed(2)} MB), .gif (${(fs.statSync(gifOut).size / 1e6).toFixed(2)} MB), ${ffprobeDuration(mp4Out).toFixed(2)}s`);
  }

  // =========================================================================
  // 3. CLIP 1: Many agent programs side by side (03-clip-side-by-side.mp4)
  // =========================================================================
  if (shouldRun("03-clip-side-by-side")) {
    console.log("[render] 03-clip-side-by-side.mp4 ...");
    const rawPath = path.join(workTmp, "03-clip1-raw.mp4");
    const outPath = path.join(opts.outDir, "03-clip-side-by-side.mp4");
    const pipe = new FramePipe(rawPath, FPS);
    const item = voMeta.items.find((x) => x.id === "03-clip-side-by-side");
    const sc = item.scenes[0];
    const vd = voDur(sc.vo_id);

    await page.evaluate(({ sub }) => {
      window.stageAPI.setLoopMode(false);
      window.stageAPI.setCursor(0, 0, false, 0);
      window.stageAPI.setMode("portal");
      window.stageAPI.setUrl("portal-url", "http://localhost:3200/#now");
      window.stageAPI.setHud({
        pill: "Side by Side",
        headline: "Claude Code, Codex, Antigravity & Grok working together",
        shortened: "",
        version: "v0.3.1",
      });
      window.stageAPI.setSubtitle(sub);
    }, { sub: sc.text });

    // Part A (5.0s): Now page with 4 planes working side by side
    await setBrokerState(broker.origin, { scenario: "now-four", version: "0.3.1" });
    await loadIframe(page, "frame-full", `${broker.origin}/#now`, ".apron");
    coverFrames["03-clip-side-by-side"] = await holdFrames(page, pipe, 5.0);

    // Part B (5.0s): Split Sign-ins & keys + real v0.3.1 sandbox versions
    await setBrokerState(broker.origin, { scenario: "access-all", version: "0.3.1" });
    await page.evaluate(() => {
      window.stageAPI.setMode("split");
      window.stageAPI.setUrl("split-url", "http://localhost:3200/#access");
      window.stageAPI.setHud({
        pill: "Official Programs",
        headline: "Your existing subscriptions · 5-hour & 7-day usage windows",
        shortened: "",
        version: "v0.3.1",
      });
      window.stageAPI.setProof(
        `<h3>Official Binaries Only</h3>
         <div class="proof-row"><span class="proof-k">Model requests</span><span class="proof-v">Unmodified official CLIs</span></div>
         <div class="proof-row"><span class="proof-k">Model API keys</span><span class="proof-v">None — uses your sign-in</span></div>
         <div class="proof-row"><span class="proof-k">Sandbox isolation</span><span class="proof-v">1 container per task</span></div>`,
        "Source: README.md & sandbox/internal/broker/official.go (v0.3.1).",
      );
    });
    await loadIframe(page, "frame-split", `${broker.origin}/#access`, "#page h1");
    coverFrames["03-clip-side-by-side"] = await animateTerminalLines(page, pipe, "split-term-pre", "split-term-title", "Real v0.3.1 sandbox check (programs_there.sh)", programsDisplay, 5.0);

    // Part C (4.5s): At a usage limit — Claude waits, Codex/Agy/Grok continue
    await setBrokerState(broker.origin, { scenario: "now-limit", version: "0.3.1" });
    await page.evaluate(() => {
      window.stageAPI.setMode("portal");
      window.stageAPI.setUrl("portal-url", "http://localhost:3200/#now");
      window.stageAPI.setHud({
        pill: "Usage Limits",
        headline: "One program hits a limit — the other three keep shipping",
        shortened: "",
        version: "v0.3.1",
      });
    });
    await loadIframe(page, "frame-full", `${broker.origin}/#now`, ".apron");
    await holdFrames(page, pipe, 4.5);

    await pipe.finish();
    muxVoiceovers({ videoPath: rawPath, clips: [{ file: voFile(sc.vo_id), at: 0.3 }], outPath });
    writeSrt(path.join(opts.outDir, "subtitles/03-clip-side-by-side.en.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.text }]);
    writeSrt(path.join(opts.outDir, "subtitles/03-clip-side-by-side.zh.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.zh }]);
    console.log(`[done] 03-clip-side-by-side.mp4 -> ${ffprobeDuration(outPath).toFixed(2)}s`);
  }

  // =========================================================================
  // 4. CLIP 2: The keys stay out of the sandbox (04-clip-keys-out.mp4)
  // =========================================================================
  if (shouldRun("04-clip-keys-out")) {
    console.log("[render] 04-clip-keys-out.mp4 ...");
    const rawPath = path.join(workTmp, "04-clip2-raw.mp4");
    const outPath = path.join(opts.outDir, "04-clip-keys-out.mp4");
    const pipe = new FramePipe(rawPath, FPS);
    const item = voMeta.items.find((x) => x.id === "04-clip-keys-out");
    const sc = item.scenes[0];
    const vd = voDur(sc.vo_id);

    await setBrokerState(broker.origin, { scenario: "now-four", version: "0.3.1" });
    await page.evaluate(({ sub }) => {
      window.stageAPI.setLoopMode(false);
      window.stageAPI.setCursor(0, 0, false, 0);
      window.stageAPI.setMode("portal");
      window.stageAPI.setUrl("portal-url", "http://localhost:3200/#tools");
      window.stageAPI.setHud({
        pill: "Keys Stay Out",
        headline: "The broker keeps the keys. No sandbox gets one.",
        shortened: "",
        version: "v0.3.1",
      });
      window.stageAPI.setSubtitle(sub);
    }, { sub: sc.text });

    // Part A (4.0s): Real Tools page
    await loadIframe(page, "frame-full", `${broker.origin}/#tools`, ".tool");
    await holdFrames(page, pipe, 4.0);

    // Part B (6.5s): Split Calls (403 Refused) + real v0.3.1 sandbox terminal verification
    await page.evaluate(() => {
      window.stageAPI.setMode("split");
      window.stageAPI.setUrl("split-url", "http://localhost:3200/#calls");
      window.stageAPI.setHud({
        pill: "Verified in v0.3.1",
        headline: "Placeholder GH_TOKEN · No Docker socket · 403 on unapproved writes",
        shortened: "",
        version: "v0.3.1",
      });
      window.stageAPI.setProof("", "Honest boundary: the active model sign-in stays in the run sandbox; GitHub & connector keys stay out (docs/threat-model.md B3d–B3f).");
    });
    await loadIframe(page, "frame-split", `${broker.origin}/#calls`, ".calls li");
    coverFrames["04-clip-keys-out"] = await animateTerminalLines(
      page,
      pipe,
      "split-term-pre",
      "split-term-title",
      "Real v0.3.1 sandbox check (container 1e955d070018)",
      sandboxKeysDisplay,
      6.5,
    );

    // Part C (4.0s): Single tool permission control (#tools/linear)
    await page.evaluate(() => {
      window.stageAPI.setMode("portal");
      window.stageAPI.setUrl("portal-url", "http://localhost:3200/#tools/linear");
      window.stageAPI.setHud({
        pill: "Per-Agent Control",
        headline: "Choose who can use each service and allow Read only, Write, or All",
        shortened: "",
        version: "v0.3.1",
      });
    });
    await loadIframe(page, "frame-full", `${broker.origin}/#tools/linear`, ".access");
    await holdFrames(page, pipe, 4.0);

    await pipe.finish();
    muxVoiceovers({ videoPath: rawPath, clips: [{ file: voFile(sc.vo_id), at: 0.3 }], outPath });
    writeSrt(path.join(opts.outDir, "subtitles/04-clip-keys-out.en.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.text }]);
    writeSrt(path.join(opts.outDir, "subtitles/04-clip-keys-out.zh.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.zh }]);
    console.log(`[done] 04-clip-keys-out.mp4 -> ${ffprobeDuration(outPath).toFixed(2)}s`);
  }

  // =========================================================================
  // 5. CLIP 3: Agent uses iPhone Simulators on your Mac (05-clip-ios-simulator.mp4)
  // =========================================================================
  if (shouldRun("05-clip-ios-simulator")) {
    console.log("[render] 05-clip-ios-simulator.mp4 ...");
    const rawPath = path.join(workTmp, "05-clip3-raw.mp4");
    const withPhonePath = path.join(workTmp, "05-clip3-phone.mp4");
    const outPath = path.join(opts.outDir, "05-clip-ios-simulator.mp4");
    const pipe = new FramePipe(rawPath, FPS);
    const item = voMeta.items.find((x) => x.id === "05-clip-ios-simulator");
    const sc = item.scenes[0];
    const vd = voDur(sc.vo_id);

    await setBrokerState(broker.origin, { scenario: "machines-running", version: "0.3.1" });
    await page.evaluate(({ sub }) => {
      window.stageAPI.setLoopMode(false);
      window.stageAPI.setCursor(0, 0, false, 0);
      window.stageAPI.setMode("mac");
      window.stageAPI.setHud({
        pill: "Mac Build VM",
        headline: "Linux sandbox sends a test plan → real iPhone Simulator on your Mac",
        shortened: "Shortened · Real Mac run: 92s total",
        version: "v0.3.1",
      });
      window.stageAPI.setSubtitle(sub);
    }, { sub: sc.text });

    const phStart = 0;
    await loadIframe(page, "frame-mac", `${broker.origin}/#machines`, "#page h1");
    await animateTerminalLines(page, pipe, "mac-log-pre", null, undefined, macLogDisplay, 12.2);
    const phEnd = pipe.seconds();

    // Close on completed task showing returned iPhone screenshot & artifacts
    await setBrokerState(broker.origin, { scenario: "now-four", version: "0.3.1" });
    await page.evaluate(() => {
      window.stageAPI.setMode("pr");
      window.stageAPI.setHud({
        pill: "Evidence Returned",
        headline: "Video, screenshots & HTML report return to the agent automatically",
        shortened: "",
        version: "v0.3.1",
      });
    });
    await loadIframe(page, "frame-pr", `${broker.origin}/#tasks/multica/${broker.wsId}/${broker.issueId}`, ".turn .say");
    await holdFrames(page, pipe, 4.8);

    await pipe.finish();
    overlayPhoneVideo({
      baseVideo: rawPath,
      phoneVideo: phoneTrim,
      bezelPng,
      outVideo: withPhonePath,
      startSec: phStart,
      endSec: phEnd,
    });
    // Grab a cover frame right when "Tapped 1" is visible on the real overlaid iPhone Simulator (~7.5s)
    const macCoverPng = path.join(workTmp, "cover-mac-frame.png");
    execFileSync("ffmpeg", ["-y", "-loglevel", "error", "-ss", "7.5", "-i", withPhonePath, "-frames:v", "1", macCoverPng]);
    coverFrames["05-clip-ios-simulator"] = fs.readFileSync(macCoverPng);

    muxVoiceovers({ videoPath: withPhonePath, clips: [{ file: voFile(sc.vo_id), at: 0.3 }], outPath });
    writeSrt(path.join(opts.outDir, "subtitles/05-clip-ios-simulator.en.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.text }]);
    writeSrt(path.join(opts.outDir, "subtitles/05-clip-ios-simulator.zh.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.zh }]);
    console.log(`[done] 05-clip-ios-simulator.mp4 -> ${ffprobeDuration(outPath).toFixed(2)}s`);
  }

  // =========================================================================
  // 6. CLIP 4: An update does not stop running work (06-clip-live-update.mp4)
  // =========================================================================
  if (shouldRun("06-clip-live-update")) {
    console.log("[render] 06-clip-live-update.mp4 ...");
    const rawPath = path.join(workTmp, "06-clip4-raw.mp4");
    const outPath = path.join(opts.outDir, "06-clip-live-update.mp4");
    const pipe = new FramePipe(rawPath, FPS);
    const item = voMeta.items.find((x) => x.id === "06-clip-live-update");
    const sc = item.scenes[0];
    const vd = voDur(sc.vo_id);

    // Part A (3.2s): Settings -> Versions & health showing 0.3.0 -> 0.3.1 Available
    await setBrokerState(broker.origin, { scenario: "update-single", version: "0.3.0", upgradesMode: "available" });
    await page.evaluate(({ sub }) => {
      window.stageAPI.setLoopMode(false);
      window.stageAPI.setCursor(0, 0, false, 0);
      window.stageAPI.setMode("portal");
      window.stageAPI.setUrl("portal-url", "http://localhost:3200/#settings/health");
      window.stageAPI.setHud({
        pill: "Live Update",
        headline: "Update Groundcrew 0.3.0 → 0.3.1 while an agent keeps working",
        shortened: "Shortened · Real update: 3m 52s (broker swap: 9s)",
        version: "0.3.0 → 0.3.1",
      });
      window.stageAPI.setSubtitle(sub);
    }, { sub: sc.text });
    await loadIframe(page, "frame-full", `${broker.origin}/#settings/health`, "#update-groundcrew");
    await holdFrames(page, pipe, 2.2);
    await animateCursorMove(page, pipe, [1200, 620], [820, 468], 0.5);
    await animateCursorClick(page, pipe, [820, 468], async () => {
      await setBrokerState(broker.origin, { scenario: "update-single", version: "0.3.0", upgradesMode: "busy" });
    });

    // Part B (7.2s): Split view — live Updating portal on left, real v0.3.0->v0.3.1 terminal + container proof on right
    await page.evaluate(() => {
      window.stageAPI.setCursor(0, 0, false, 0);
      window.stageAPI.setMode("split");
      window.stageAPI.setUrl("split-url", "http://localhost:3200/#settings/health");
      window.stageAPI.setProof(
        `<h3>Real Measured Proof (Linux DinD Capture)</h3>
         <div class="proof-row"><span class="proof-k">Broker container</span><span class="proof-v warn">085f883a → 7a6fd977 (9s swap)</span></div>
         <div class="proof-row"><span class="proof-k">Active sandbox</span><span class="proof-v">75f2836cd509 (same start time!)</span></div>
         <div class="proof-row"><span class="proof-k">Active runs</span><span class="proof-v">1 continued · 0 lost · exited: false</span></div>`,
        "Verified via Sigstore cosign before swap; automatic rollback if new broker fails (docs/updates.md).",
      );
    });
    await loadIframe(page, "frame-split", `${broker.origin}/#settings/health`, "#page h1");
    coverFrames["06-clip-live-update"] = await animateTerminalLines(
      page,
      pipe,
      "split-term-pre",
      "split-term-title",
      "dev@demo-host — Real groundcrew update (0.3.0 → 0.3.1)",
      updateDisplay,
      7.2,
    );

    // Part C (3.6s): Completed state — 0.3.1 Installed, 1 run continued, signature valid
    await setBrokerState(broker.origin, { scenario: "update-single", version: "0.3.1", upgradesMode: "done" });
    await page.evaluate(() => {
      window.stageAPI.setMode("portal");
      window.stageAPI.setUrl("portal-url", "http://localhost:3200/#settings/health");
      window.stageAPI.setHud({
        pill: "Zero Lost Runs",
        headline: "v0.3.1 running · Sigstore signature valid · 1 active run continued",
        shortened: "",
        version: "v0.3.1",
      });
    });
    await loadIframe(page, "frame-full", `${broker.origin}/#settings/health`, "#page h1");
    await holdFrames(page, pipe, 3.6);

    await pipe.finish();
    muxVoiceovers({ videoPath: rawPath, clips: [{ file: voFile(sc.vo_id), at: 0.3 }], outPath });
    writeSrt(path.join(opts.outDir, "subtitles/06-clip-live-update.en.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.text }]);
    writeSrt(path.join(opts.outDir, "subtitles/06-clip-live-update.zh.srt"), [{ start: 0.3, end: 0.3 + vd, text: sc.zh }]);
    console.log(`[done] 06-clip-live-update.mp4 -> ${ffprobeDuration(outPath).toFixed(2)}s`);
  }

  // =========================================================================
  // 7. COVER PICTURES (6 x 1280x720 crisp PNGs)
  // =========================================================================
  console.log("[render] Generating 6 cover pictures (1280x720) ...");
  const coverSpecs = [
    {
      id: "01-demo-full",
      badge: "FULL DEMO · 76s",
      title: "Connect your coding agents to everything they need.",
      subtitle: "One command to install, your own subscriptions, isolated sandboxes, real Mac tests, and PRs back.",
      tag1: "Groundcrew v0.3.1",
      tag2: "Apache-2.0 · Self-hosted",
    },
    {
      id: "02-readme-loop",
      badge: "README SILENT LOOP · 19s",
      title: "Set it up once, and just use it.",
      subtitle: "19-second silent overview built for README and landing pages — crisp at 800 px width and under 5 MB.",
      tag1: "No sound needed",
      tag2: "GIF + MP4 ≤ 5 MB",
    },
    {
      id: "03-clip-side-by-side",
      badge: "SHORT CLIP 1 · 15s",
      title: "Many agent programs side by side.",
      subtitle: "Run official Claude Code, Codex, Antigravity & Grok CLIs together with live 5h/7d usage tracking.",
      tag1: "4 Official CLIs",
      tag2: "No Model API Key",
    },
    {
      id: "04-clip-keys-out",
      badge: "SHORT CLIP 2 · 15s",
      title: "The keys stay out of the sandbox.",
      subtitle: "Placeholder GH_TOKEN, deny-by-default egress, broker proxy & 403 enforcement on unapproved writes.",
      tag1: "GitHub Proxy",
      tag2: "Per-Agent Permissions",
    },
    {
      id: "05-clip-ios-simulator",
      badge: "SHORT CLIP 3 · 17s",
      title: "iPhone Simulators on your own Mac.",
      subtitle: "Linux sandboxes queue Xcode, XCUITest & Maestro test plans on your Apple silicon Mac build VM.",
      tag1: "Real Simulator Recording",
      tag2: "132 Services Off",
    },
    {
      id: "06-clip-live-update",
      badge: "SHORT CLIP 4 · 14s",
      title: "Updates do not stop running work.",
      subtitle: "Real v0.3.0 → v0.3.1 Sigstore-verified update: broker swaps in 9 s while sandboxes keep running.",
      tag1: "Sigstore Verified",
      tag2: "0 Lost Runs",
    },
  ];
  const cp = await browser.newPage({ viewport: { width: 1280, height: 720 } });
  for (const spec of coverSpecs) {
    if (!coverFrames[spec.id]) continue;
    const shotDataUrl = `data:image/png;base64,${coverFrames[spec.id].toString("base64")}`;
    await cp.setContent(buildCoverHTML({ ...spec, shotDataUrl, fontUrl }));
    await cp.waitForTimeout(150);
    await cp.screenshot({ path: path.join(opts.outDir, `covers/${spec.id}.png`) });
  }
  await cp.close();

  await browser.close();
  await broker.close();
  fs.rmSync(workTmp, { recursive: true, force: true });

  // Build manifest.json
  const files = [];
  for (const name of [
    "01-demo-full.mp4",
    "02-readme-loop.gif",
    "02-readme-loop.mp4",
    "03-clip-side-by-side.mp4",
    "04-clip-keys-out.mp4",
    "05-clip-ios-simulator.mp4",
    "06-clip-live-update.mp4",
  ]) {
    const fp = path.join(opts.outDir, name);
    if (!fs.existsSync(fp)) continue;
    files.push({
      file: name,
      bytes: fs.statSync(fp).size,
      duration_s: Number(ffprobeDuration(fp).toFixed(2)),
      resolution: ffprobeSize(fp),
      sha256: sha256File(fp),
    });
  }
  for (const spec of coverSpecs) {
    const fp = path.join(opts.outDir, `covers/${spec.id}.png`);
    if (!fs.existsSync(fp)) continue;
    files.push({
      file: `covers/${spec.id}.png`,
      bytes: fs.statSync(fp).size,
      resolution: ffprobeSize(fp),
      sha256: sha256File(fp),
    });
  }
  const manifest = {
    ref: opts.ref,
    generated_at: new Date().toISOString(),
    stage_errors: stageErrors,
    measured_captures: caps.summary,
    files,
  };
  fs.writeFileSync(path.join(opts.outDir, "manifest.json"), JSON.stringify(manifest, null, 2));
  console.log("\n=== RENDER MANIFEST ===");
  console.log(JSON.stringify(manifest, null, 2));
  if (stageErrors.length) {
    console.error("Stage JS errors detected:", stageErrors);
    process.exit(1);
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
