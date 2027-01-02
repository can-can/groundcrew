// Canvas stage HTML/CSS/JS builder for filming Groundcrew v0.3.1 in Playwright.
// Renders a crisp 1920x1080 stage around the live portal iframe, real terminal
// captures, iPhone bezel cutout (for FFmpeg video overlay), PR preview card,
// animated cursor, subtitles, and "Shortened" badges.

export const STAGE_W = 1920;
export const STAGE_H = 1080;

// Exact integer pixel box of the iPhone screen inside Mode D (split-mac-iphone)
// Aspect ratio matches real Mac Simulator video 588x1280 (0.459375) -> 356x774.
export const PHONE_BOX = { x: 1422, y: 146, w: 356, h: 774, r: 39 };
// The same screen in the large panel of the README loop.
export const LOOP_PHONE_BOX = { x: 1500, y: 302, w: 330, h: 718, r: 36 };

export function buildStageHTML({ portalOrigin, fontUrl, macShotDataUrl }) {
  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<style>
${fontUrl ? `@font-face { font-family: "Overpass Variable"; src: url("${fontUrl}") format("woff2"); font-weight: 100 900; font-display: block; }` : ""}
* { box-sizing: border-box; margin: 0; padding: 0; }
html, body {
  width: 1920px; height: 1080px; overflow: hidden;
  font-family: "Overpass Variable", "Noto Sans", system-ui, sans-serif;
  background: #0b2c21;
  color: #eaf4ee;
  -webkit-font-smoothing: antialiased;
}
#stage {
  position: relative; width: 1920px; height: 1080px;
  background:
    linear-gradient(rgba(255,255,255,0.032) 1px, transparent 1px),
    linear-gradient(90deg, rgba(255,255,255,0.032) 1px, transparent 1px),
    radial-gradient(ellipse at 20% 0%, #154e3a 0%, #0b2c21 62%, #071e16 100%);
  background-size: 48px 48px, 48px 48px, 100% 100%;
}

/* ---- Top HUD ---- */
#hud {
  position: absolute; top: 0; left: 0; right: 0; height: 78px;
  padding: 0 46px;
  display: flex; align-items: center; justify-content: space-between;
  z-index: 20;
}
#hud-left { display: flex; align-items: center; gap: 16px; min-width: 0; }
.gc-logo {
  width: 38px; height: 38px; border-radius: 9px;
  background: #175c43; border: 1.5px solid #2e8a67;
  display: grid; place-items: center; flex-shrink: 0;
  box-shadow: 0 4px 14px rgba(0,0,0,0.3);
}
.step-pill {
  padding: 6px 14px; border-radius: 999px;
  background: #ffc917; color: #14201b;
  font-weight: 800; font-size: 17px; letter-spacing: 0.01em;
  white-space: nowrap; flex-shrink: 0;
}
.step-pill.hidden { display: none; }
#headline {
  font-size: 27px; font-weight: 700; color: #f5fbf7;
  letter-spacing: -0.01em; white-space: nowrap;
}

#hud-right { display: flex; align-items: center; gap: 12px; flex-shrink: 0; }
.shortened-badge {
  display: inline-flex; align-items: center; gap: 8px;
  padding: 7px 16px; border-radius: 999px;
  background: #fbeabd; color: #634000; border: 1.5px solid #e6b84c;
  font-size: 17px; font-weight: 700;
  box-shadow: 0 4px 16px rgba(0,0,0,0.28);
}
.shortened-badge.hidden { display: none; }
.ver-pill {
  padding: 6px 13px; border-radius: 999px;
  background: rgba(255,255,255,0.1); color: #cde2d6;
  border: 1px solid rgba(255,255,255,0.18);
  font-size: 15px; font-weight: 700;
}

/* ---- Main Canvas ---- */
#body {
  position: absolute; top: 82px; left: 46px; right: 46px; bottom: 86px;
}

.panel { display: none; width: 100%; height: 100%; }
.panel.active { display: flex; }

/* Browser window chrome */
.win {
  background: #edf0ea; border-radius: 16px; overflow: hidden;
  border: 1.5px solid rgba(255,255,255,0.16);
  box-shadow: 0 24px 60px rgba(0,0,0,0.45);
  display: flex; flex-direction: column;
}
.win-bar {
  position: relative; height: 36px; background: #162620; color: #a9cbbb;
  display: flex; align-items: center; padding: 0 14px; gap: 10px;
  flex-shrink: 0; border-bottom: 1px solid rgba(255,255,255,0.08);
}
.dots { display: flex; gap: 7px; }
.dots i { width: 11px; height: 11px; border-radius: 50%; display: block; }
.dots i:nth-child(1) { background: #ef6b5b; }
.dots i:nth-child(2) { background: #f2be4f; }
.dots i:nth-child(3) { background: #52c074; }
.win-url {
  margin: 0 auto; padding: 3px 16px; border-radius: 6px;
  background: rgba(255,255,255,0.07); color: #d6e7dd;
  font-family: "DejaVu Sans Mono", ui-monospace, monospace; font-size: 13px;
}
/* The portal runs on sample-broker.mjs: each portal window says so. */
.sample-tag {
  position: absolute; right: 10px; padding: 0 14px; border-radius: 999px;
  background: #cfe6ff; color: #0d2f52; font-size: 20px; line-height: 28px; font-weight: 800;
}
.win-body { position: relative; flex: 1; overflow: hidden; background: #edf0ea; }
.portal-frame {
  border: 0; transform-origin: top left; display: block; background: #edf0ea;
}

/* Terminal chrome */
.term {
  background: #0d1613; border-radius: 16px; overflow: hidden;
  border: 1.5px solid rgba(255,255,255,0.16);
  box-shadow: 0 24px 60px rgba(0,0,0,0.5);
  display: flex; flex-direction: column;
}
.term-bar {
  height: 38px; background: #15231e; color: #9fc0b0;
  display: flex; align-items: center; padding: 0 16px; gap: 10px;
  flex-shrink: 0; border-bottom: 1px solid rgba(255,255,255,0.08);
  font-family: "DejaVu Sans Mono", monospace; font-size: 14px;
}
.term-title { margin: 0 auto; color: #cce3d6; font-weight: 700; }
.term-pre {
  flex: 1; padding: 26px 30px; overflow: hidden;
  font-family: "DejaVu Sans Mono", ui-monospace, monospace;
  font-size: 22px; line-height: 1.52; color: #e2f0e8;
  white-space: pre-wrap; word-break: break-word;
}
.term.compact .term-pre { padding: 18px 22px; font-size: 17.5px; line-height: 1.48; }
.t-prompt { color: #ffc917; font-weight: 700; }
.t-cmd { color: #ffffff; font-weight: 700; }
.t-head { color: #7ae2b5; font-weight: 700; }
.t-ok { color: #67e09f; font-weight: 700; }
.t-warn { color: #ffd666; font-weight: 700; }
.t-err { color: #ff8f82; font-weight: 700; }
.t-dim { color: #8aa799; }
.t-link { color: #8ec5ff; text-decoration: underline; }
.t-cursor {
  display: inline-block; width: 11px; height: 22px; vertical-align: -3px;
  background: #ffc917; margin-left: 3px;
}

/* Mode A: Full Portal */
#mode-portal { align-items: center; justify-content: center; }
#mode-portal .win { width: 100%; height: 100%; }

/* Mode B: Terminal Center */
#mode-terminal { align-items: center; justify-content: center; }
#mode-terminal .term { width: 1580px; height: 840px; }

/* Mode C: Split Portal + Terminal / Proof */
#mode-split { gap: 24px; align-items: stretch; }
#mode-split .split-left { width: 1080px; height: 100%; }
#mode-split .split-right { flex: 1; height: 100%; display: flex; flex-direction: column; gap: 18px; }
.proof-card {
  background: #11221c; border: 1.5px solid #23493a; border-radius: 14px;
  padding: 18px 22px; color: #e7f4ec;
}
.proof-card h3 { font-size: 18px; font-weight: 800; color: #ffc917; margin-bottom: 10px; }
.proof-row {
  display: flex; justify-content: space-between; align-items: baseline;
  padding: 6px 0; border-bottom: 1px solid rgba(255,255,255,0.08);
  font-size: 15.5px; gap: 12px;
}
.proof-row:last-child { border-bottom: 0; }
.proof-k { color: #9ec1b1; }
.proof-v { font-family: "DejaVu Sans Mono", monospace; font-weight: 700; color: #7ae2b5; text-align: right; }
.proof-v.warn { color: #ffd666; }
.proof-v.bad { color: #ff8f82; }
.honest-note {
  background: rgba(255,255,255,0.06); border: 1px solid rgba(255,255,255,0.14);
  border-radius: 10px; padding: 11px 15px; font-size: 14px; color: #bdd5c8; line-height: 1.4;
}

/* Mode D: Split Mac Portal + Log (left) & iPhone Simulator Bezel (right) */
#mode-mac { position: relative; width: 100%; height: 100%; }
#mac-left {
  position: absolute; top: 0; left: 0; width: 1296px; height: 100%;
  display: flex; flex-direction: column; gap: 18px;
}
#mac-portal-win { height: 530px; width: 100%; }
#mac-log-term { flex: 1; width: 100%; }
#mac-phone-wrap {
  position: absolute;
  left: ${PHONE_BOX.x - 46 - 14}px;
  top: ${PHONE_BOX.y - 82 - 14}px;
  width: ${PHONE_BOX.w + 28}px;
  height: ${PHONE_BOX.h + 28}px;
  border-radius: 50px;
  background: #141817;
  border: 3px solid #44534c;
  box-shadow: 0 28px 70px rgba(0,0,0,0.62);
  padding: 11px;
}
#mac-phone-screen {
  width: ${PHONE_BOX.w}px; height: ${PHONE_BOX.h}px;
  border-radius: 39px; background: #000000;
  overflow: hidden; position: relative;
}
#mac-phone-label {
  position: absolute;
  left: ${PHONE_BOX.x - 46 - 14}px;
  top: ${PHONE_BOX.y - 82 + PHONE_BOX.h + 22}px;
  width: ${PHONE_BOX.w + 28}px;
  text-align: center; font-size: 16px; font-weight: 700; color: #bfe0cf;
}

/* Mode E: Split Task Portal (left) + PR with real screenshot (right) */
#mode-pr { gap: 24px; align-items: stretch; }
#mode-pr .pr-left { width: 1170px; height: 100%; }
#mode-pr .pr-right {
  flex: 1; height: 100%; background: #ffffff; color: #16201b;
  border-radius: 16px; overflow: hidden;
  border: 1.5px solid rgba(255,255,255,0.2);
  box-shadow: 0 24px 60px rgba(0,0,0,0.45);
  display: flex; flex-direction: column;
}
.pr-head {
  background: #f6f8fa; border-bottom: 1px solid #d8dee4; padding: 18px 22px;
}
.pr-repo { font-size: 14px; color: #57606a; font-weight: 600; margin-bottom: 6px; }
.pr-title { font-size: 22px; font-weight: 800; color: #1f2328; margin-bottom: 10px; }
.pr-badges { display: flex; gap: 10px; align-items: center; flex-wrap: wrap; }
.pr-open {
  background: #1f883d; color: #fff; font-weight: 700; font-size: 14px;
  padding: 4px 12px; border-radius: 999px;
}
.pr-meta { font-size: 14px; color: #57606a; }
.pr-body { padding: 18px 22px; flex: 1; display: flex; flex-direction: column; gap: 14px; }
.pr-check {
  background: #dafbe1; border: 1px solid #82e596; color: #116329;
  border-radius: 10px; padding: 10px 14px; font-size: 15px; font-weight: 700;
}
.pr-shot-box {
  flex: 1; display: flex; align-items: center; justify-content: center; gap: 18px;
  background: #f3f5f1; border: 1px solid #d8ddd6; border-radius: 12px; padding: 14px;
}
.pr-shot-box img {
  height: 455px; width: auto; border-radius: 26px;
  border: 6px solid #16201b; box-shadow: 0 12px 28px rgba(0,0,0,0.22);
}
.pr-shot-notes { flex: 1; display: flex; flex-direction: column; gap: 10px; font-size: 15px; color: #2a3730; }
.pr-shot-notes b { color: #0f3a2c; font-size: 16px; }
.pr-chip {
  display: inline-block; padding: 4px 10px; border-radius: 8px;
  background: #d9eee3; color: #12694a; font-weight: 700; font-size: 13.5px;
}

/* Mode F: Outro / Hero Card */
#mode-outro {
  align-items: center; justify-content: center; flex-direction: column;
  text-align: center; gap: 26px; padding: 40px 120px;
}
.outro-mark {
  width: 84px; height: 84px; border-radius: 22px;
  background: #175c43; border: 2px solid #3ca17b;
  display: grid; place-items: center;
  box-shadow: 0 16px 40px rgba(0,0,0,0.4);
}
.outro-title { font-size: 62px; font-weight: 800; letter-spacing: -0.02em; color: #ffffff; }
.outro-pitch { font-size: 32px; font-weight: 500; color: #d3e9dc; max-width: 1120px; line-height: 1.38; }
.outro-cmd {
  margin-top: 10px; padding: 20px 34px; border-radius: 14px;
  background: #0d1613; border: 2px solid #ffc917;
  font-family: "DejaVu Sans Mono", monospace; font-size: 27px; color: #ffc917; font-weight: 700;
  box-shadow: 0 14px 36px rgba(0,0,0,0.45);
}
.outro-foot { font-size: 20px; color: #9fc2b1; font-weight: 600; margin-top: 6px; }

/* Mode G: README loop. One title and one large panel for each scene. The GIF is
   800 px wide, so 1 px there is 2.4 px here: no text below 30 px on this stage. */
#mode-loop { position: relative; }
#loop-title {
  position: absolute; top: 28px; left: 36px; right: 36px; height: 164px;
  display: flex; align-items: center; justify-content: center; white-space: pre-line;
  text-align: center; font-size: 66px; line-height: 80px; font-weight: 800;
  letter-spacing: -0.02em; color: #ffffff;
}
#loop-panel {
  position: absolute; top: 212px; left: 36px; width: 1848px; height: 838px;
  border-radius: 20px; overflow: hidden; background: #0d1613;
  box-shadow: 0 0 0 2px rgba(255,255,255,0.18), 0 24px 60px rgba(0,0,0,0.45);
}
#loop-bar {
  height: 60px; padding: 0 12px 0 28px; background: #162620; color: #cfe5d9;
  display: flex; align-items: center; justify-content: space-between;
  font-size: 30px; font-weight: 700;
}
#loop-tag { padding: 0 22px; border-radius: 999px; font-size: 30px; line-height: 44px; font-weight: 800; }
#loop-tag.sample { background: #cfe6ff; color: #0d2f52; }
#loop-tag.real { background: #fbeabd; color: #634000; }
#loop-body { position: relative; height: 778px; overflow: hidden; }
.loop-view { display: none; position: absolute; inset: 0; }
.loop-view.active { display: block; }
#loop-portal { background: #edf0ea; }
#frame-loop { position: absolute; top: 0; left: 0; }
#loop-term {
  padding: 0 52px; flex-direction: column; justify-content: space-evenly;
  font-family: "DejaVu Sans Mono", ui-monospace, monospace; color: #e2f0e8;
}
#loop-term.active { display: flex; }
#loop-term.phone { right: 406px; padding: 0 0 0 40px; }
#loop-term div { font-size: 37px; line-height: 50px; white-space: pre-wrap; overflow-wrap: anywhere; }
#loop-term.phone div { font-size: 32px; line-height: 44px; padding-left: 9ch; text-indent: -9ch; }
#loop-term.install div { font-size: 34px; }
#loop-term.install .loop-cmd {
  padding: 32px 0; border: 4px solid #ffc917; border-radius: 18px; background: #14231d;
  color: #ffc917; font-size: 52px; line-height: 64px; font-weight: 700; text-align: center;
}
#loop-phone {
  display: none; position: absolute; border-radius: 50px; background: #141817;
  left: ${LOOP_PHONE_BOX.x - 36 - 14}px; top: ${LOOP_PHONE_BOX.y - 272 - 14}px;
  width: ${LOOP_PHONE_BOX.w + 28}px; height: ${LOOP_PHONE_BOX.h + 28}px;
}
#loop-phone.active { display: block; }
#loop-pr { background: #ffffff; color: #1f2328; }
#loop-pr .left {
  position: absolute; top: 0; bottom: 0; left: 52px; width: 1230px;
  display: flex; flex-direction: column; justify-content: space-evenly;
}
#loop-pr h2 { font-size: 76px; line-height: 1.1; font-weight: 800; letter-spacing: -0.02em; }
#loop-pr .meta { display: flex; align-items: center; gap: 22px; font-size: 34px; color: #57606a; }
#loop-pr .open { background: #1f883d; color: #fff; font-weight: 800; padding: 6px 28px; border-radius: 999px; }
#loop-pr .check {
  background: #dafbe1; border: 2px solid #82e596; color: #116329; border-radius: 16px;
  padding: 18px 28px; font-size: 38px; line-height: 58px; font-weight: 700;
}
#loop-pr .files { font-size: 34px; line-height: 52px; color: #2a3730; }
#loop-pr .files b { color: #12694a; }
#loop-pr .shot {
  position: absolute; top: 0; bottom: 0; right: 0; width: 510px; background: #e4ebe5;
  display: flex; flex-direction: column; align-items: center; justify-content: space-evenly;
  font-size: 30px; line-height: 36px; font-weight: 700; color: #0f3a2c; text-align: center;
}
#loop-pr .shot img { height: 650px; border: 9px solid #16201b; border-radius: 42px; }

/* ---- Subtitle Bar ---- */
#sub-wrap {
  position: absolute; left: 46px; right: 46px; bottom: 16px; height: 58px;
  display: flex; align-items: center; justify-content: center; z-index: 25;
}
#stage.loop-mode #sub-wrap, #stage.loop-mode #hud { display: none; }
#stage.loop-mode #body { top: 0; left: 0; right: 0; bottom: 0; }
#subtitle {
  padding: 10px 26px; border-radius: 12px;
  background: rgba(8, 22, 17, 0.88);
  border: 1px solid rgba(255,255,255,0.16);
  color: #f4faf6; font-size: 23px; font-weight: 600; line-height: 1.3;
  text-align: center; max-width: 1660px; white-space: pre-line;
  box-shadow: 0 8px 24px rgba(0,0,0,0.35);
}
#subtitle.hidden { opacity: 0; }

/* ---- Floating Pointer Cursor ---- */
#cursor {
  position: absolute; top: 0; left: 0; width: 32px; height: 32px;
  pointer-events: none; z-index: 40; opacity: 0;
  transform: translate(960px, 540px);
  filter: drop-shadow(0 4px 8px rgba(0,0,0,0.45));
}
#ripple {
  position: absolute; top: 0; left: 0; width: 46px; height: 46px;
  margin-left: -23px; margin-top: -23px; border-radius: 50%;
  border: 4px solid #ffc917; background: rgba(255, 201, 23, 0.25);
  pointer-events: none; z-index: 39; opacity: 0;
}

/* ---- Highlight Callout Banner (top-center overlay inside portal) ---- */
#callout {
  position: absolute; top: 104px; right: 70px; z-index: 30;
  padding: 12px 20px; border-radius: 12px;
  background: #14211b; border: 2px solid #ffc917; color: #ffffff;
  font-size: 20px; font-weight: 700; box-shadow: 0 12px 30px rgba(0,0,0,0.42);
  display: none;
}
#callout.show { display: block; }
</style>
</head>
<body>
<div id="stage">
  <div id="hud">
    <div id="hud-left">
      <div class="gc-logo" aria-hidden="true">
        <svg width="24" height="24" viewBox="0 0 24 24" fill="none">
          <path d="M5 20L10.3 4h3.4L19 20h-3.1l-1.2-3.8H9.3L8.1 20H5Zm5.2-6.6h3.6L12 7.3l-1.8 6.1Z" fill="#ffc917"/>
        </svg>
      </div>
      <span id="step-pill" class="step-pill">Groundcrew</span>
      <span id="headline">Connect your coding agents to everything they need.</span>
    </div>
    <div id="hud-right">
      <span id="shortened" class="shortened-badge hidden">Shortened</span>
      <span id="ver-pill" class="ver-pill">v0.3.1</span>
    </div>
  </div>

  <div id="body">
    <!-- Mode A: Full Portal -->
    <div id="mode-portal" class="panel active">
      <div class="win">
        <div class="win-bar">
          <div class="dots"><i></i><i></i><i></i></div>
          <div id="portal-url" class="win-url">http://localhost:3200/#now</div>
          <span class="sample-tag">Sample data</span>
        </div>
        <div class="win-body">
          <iframe id="frame-full" class="portal-frame" src="${portalOrigin}/#now" style="width:1426px;height:684px;transform:scale(1.281);"></iframe>
        </div>
      </div>
    </div>

    <!-- Mode B: Terminal Center -->
    <div id="mode-terminal" class="panel">
      <div class="term">
        <div class="term-bar">
          <div class="dots"><i></i><i></i><i></i></div>
          <div id="term-title" class="term-title">dev@demo-host — Groundcrew v0.3.1</div>
        </div>
        <pre id="term-pre" class="term-pre"></pre>
      </div>
    </div>

    <!-- Mode C: Split Portal + Terminal / Proof -->
    <div id="mode-split" class="panel">
      <div class="win split-left">
        <div class="win-bar">
          <div class="dots"><i></i><i></i><i></i></div>
          <div id="split-url" class="win-url">http://localhost:3200/#tools</div>
          <span class="sample-tag">Sample data</span>
        </div>
        <div class="win-body">
          <iframe id="frame-split" class="portal-frame" src="about:blank" style="width:1240px;height:1005px;transform:scale(0.871);"></iframe>
        </div>
      </div>
      <div class="split-right">
        <div class="term compact" style="flex:1;">
          <div class="term-bar">
            <div class="dots"><i></i><i></i><i></i></div>
            <div id="split-term-title" class="term-title">sandbox — verified on v0.3.1</div>
          </div>
          <pre id="split-term-pre" class="term-pre"></pre>
        </div>
        <div id="split-proof" class="proof-card" style="display:none;"></div>
        <div id="split-note" class="honest-note" style="display:none;"></div>
      </div>
    </div>

    <!-- Mode D: Mac Build VM + Real iPhone Simulator Bezel -->
    <div id="mode-mac" class="panel">
      <div id="mac-left">
        <div id="mac-portal-win" class="win">
          <div class="win-bar">
            <div class="dots"><i></i><i></i><i></i></div>
            <div class="win-url">http://localhost:3200/#machines</div>
          <span class="sample-tag">Sample data</span>
          </div>
          <div class="win-body">
            <iframe id="frame-mac" class="portal-frame" src="about:blank" style="width:1360px;height:518px;transform:scale(0.952);"></iframe>
          </div>
        </div>
        <div id="mac-log-term" class="term compact">
          <div class="term-bar">
            <div class="dots"><i></i><i></i><i></i></div>
            <div class="term-title">macos-run test macos/sample/plan.yml — real Mac build VM log</div>
          </div>
          <pre id="mac-log-pre" class="term-pre"></pre>
        </div>
      </div>
      <div id="mac-phone-wrap">
        <div id="mac-phone-screen"></div>
      </div>
      <div id="mac-phone-label">Real iPhone 17 Simulator<br/>iOS 27.2 · Maestro film</div>
    </div>

    <!-- Mode E: Task Detail + Pull Request with real screenshot -->
    <div id="mode-pr" class="panel">
      <div class="win pr-left">
        <div class="win-bar">
          <div class="dots"><i></i><i></i><i></i></div>
          <div class="win-url">http://localhost:3200/#tasks</div>
          <span class="sample-tag">Sample data</span>
        </div>
        <div class="win-body">
          <iframe id="frame-pr" class="portal-frame" src="about:blank" style="width:1320px;height:990px;transform:scale(0.886);"></iframe>
        </div>
      </div>
      <div class="pr-right">
        <div class="pr-head">
          <div class="pr-repo">demo/export-app · Pull Request #12 (sample)</div>
          <div class="pr-title">Add the export button</div>
          <div class="pr-badges">
            <span class="pr-open">Open</span>
            <span class="pr-meta">Ben opened from sandbox · 2 checks passed on mac-1</span>
          </div>
        </div>
        <div class="pr-body">
          <div class="pr-check">✓ macos/sample/plan.yml — 2 passed, 0 failed (XCUITest 11s · Maestro 18s)</div>
          <div class="pr-shot-box">
            <img src="${macShotDataUrl}" alt="Real iPhone Simulator screenshot: Tapped 1" />
            <div class="pr-shot-notes">
              <div><b>Returned Evidence</b></div>
              <div><span class="pr-chip">Real iOS Screenshot</span></div>
              <div>Captured on iPhone 17 Simulator (132 background services off via simslim).</div>
              <div><b>Files returned to task:</b></div>
              <div style="font-family:'DejaVu Sans Mono',monospace;font-size:13.5px;color:#12694a;">
                artifacts/test/report.html<br/>
                artifacts/test/shots/tapped.jpg<br/>
                artifacts/test/videos/check.mp4
              </div>
              <div style="font-size:13.5px;color:#55625b;margin-top:6px;">
                Comment on the live artifact in Groundcrew to continue in the same sandbox.
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Mode F: Outro -->
    <div id="mode-outro" class="panel">
      <div class="outro-mark">
        <svg width="50" height="50" viewBox="0 0 24 24" fill="none">
          <path d="M5 20L10.3 4h3.4L19 20h-3.1l-1.2-3.8H9.3L8.1 20H5Zm5.2-6.6h3.6L12 7.3l-1.8 6.1Z" fill="#ffc917"/>
        </svg>
      </div>
      <div class="outro-title">Groundcrew</div>
      <div class="outro-pitch">Groundcrew connects your coding agents to everything they need.<br/>Set it up once, and just use it.</div>
      <div class="outro-cmd">curl -fsSL https://ez2.dev/groundcrew/install.sh | sh</div>
      <div class="outro-foot">github.com/can-can/groundcrew · Apache-2.0 · Release v0.3.1</div>
    </div>

    <!-- Mode G: README loop -->
    <div id="mode-loop" class="panel">
      <div id="loop-title"></div>
      <div id="loop-panel">
        <div id="loop-bar"><span id="loop-label"></span><span id="loop-tag"></span></div>
        <div id="loop-body">
          <div id="loop-portal" class="loop-view"><iframe id="frame-loop" class="portal-frame" src="about:blank"></iframe></div>
          <div id="loop-term" class="loop-view"></div>
          <div id="loop-phone"></div>
          <div id="loop-pr" class="loop-view">
            <div class="left">
              <h2>Add the export button</h2>
              <div class="meta"><span class="open">Open</span><span>Ben opened from sandbox</span></div>
              <div class="check">✓ XCUITest passed (11 s)<br/>✓ Maestro passed (18 s)</div>
              <div class="files"><b>Returned to the task:</b><br/>test report · screenshots · video</div>
            </div>
            <div class="shot"><img src="${macShotDataUrl}" alt="Real iPhone Simulator screenshot: Tapped 1" />Real Simulator screenshot</div>
          </div>
        </div>
      </div>
    </div>
  </div>

  <div id="callout"></div>
  <div id="sub-wrap"><div id="subtitle" class="hidden"></div></div>

  <div id="ripple"></div>
  <svg id="cursor" viewBox="0 0 28 28" fill="none">
    <path d="M4 3l19 10.5-8.2 2.4-3.7 8.1L4 3Z" fill="#ffffff" stroke="#14201b" stroke-width="2" stroke-linejoin="round"/>
  </svg>
</div>

<script>
// A text that needs two lines breaks where the lines are about equally long, and
// if possible after a punctuation mark. Without this, one word can stay alone.
function balanceLines(text, el, maxWidth) {
  const cs = getComputedStyle(el);
  const ctx = document.createElement("canvas").getContext("2d");
  ctx.font = cs.fontWeight + " " + cs.fontSize + " " + cs.fontFamily;
  const width = (s) => ctx.measureText(s).width;
  const total = width(text);
  if (total <= maxWidth) return text;
  const words = text.split(" ");
  let best = null;
  for (let i = 1; i < words.length; i++) {
    const a = words.slice(0, i).join(" ");
    const b = words.slice(i).join(" ");
    if (Math.max(width(a), width(b)) > maxWidth) continue;
    const cost = Math.abs(width(a) - width(b)) - (/[.,:]$/.test(a) ? total * 0.15 : 0);
    if (!best || cost < best.cost) best = { cost, text: a + "\\n" + b };
  }
  return best ? best.text : text;
}
window.stageAPI = {
  setLoopMode(on) {
    document.getElementById("stage").classList.toggle("loop-mode", !!on);
  },
  setHud({ pill, headline, shortened, version }) {
    const sp = document.getElementById("step-pill");
    if (pill) { sp.textContent = pill; sp.classList.remove("hidden"); } else { sp.classList.add("hidden"); }
    if (headline !== undefined) document.getElementById("headline").textContent = headline;
    const sh = document.getElementById("shortened");
    if (shortened) { sh.textContent = shortened; sh.classList.remove("hidden"); } else { sh.classList.add("hidden"); }
    if (version !== undefined) document.getElementById("ver-pill").textContent = version;
  },
  setMode(mode) {
    for (const el of document.querySelectorAll(".panel")) el.classList.remove("active");
    const target = document.getElementById("mode-" + mode);
    if (target) target.classList.add("active");
  },
  setSubtitle(text) {
    const el = document.getElementById("subtitle");
    if (!text) { el.classList.add("hidden"); el.textContent = ""; }
    else { el.textContent = balanceLines(text, el, 1606); el.classList.remove("hidden"); }
  },
  // One scene of the README loop. view: portal | term | pr.
  setLoopScene({ title, label, tag, real, view, termClass = "", phone = false }) {
    document.getElementById("loop-title").textContent = title;
    document.getElementById("loop-label").textContent = label;
    const t = document.getElementById("loop-tag");
    t.textContent = tag;
    t.className = real ? "real" : "sample";
    for (const el of document.querySelectorAll(".loop-view")) el.classList.remove("active", "phone", "install");
    const v = document.getElementById("loop-" + view);
    v.classList.add("active");
    if (termClass) v.classList.add(termClass);
    document.getElementById("loop-phone").classList.toggle("active", phone);
  },
  setLoopTerm(htmlLines) {
    document.getElementById("loop-term").innerHTML = htmlLines.join("");
  },
  // Show the area (x, y, w) of the portal page as wide as the panel.
  setLoopClip({ x, y, w }) {
    const k = 1848 / w;
    document.getElementById("frame-loop").style.transform = "scale(" + k + ") translate(" + -x + "px," + -y + "px)";
  },
  setLoopFrameSize(w, h) {
    const f = document.getElementById("frame-loop");
    f.style.width = w + "px";
    f.style.height = h + "px";
  },
  setCallout(text) {
    const el = document.getElementById("callout");
    if (!text) { el.classList.remove("show"); el.textContent = ""; }
    else { el.textContent = text; el.classList.add("show"); }
  },
  setTerminal(targetId, titleId, title, htmlLines) {
    if (titleId && title !== undefined) document.getElementById(titleId).textContent = title;
    document.getElementById(targetId).innerHTML = htmlLines.join("\\n");
  },
  setProof(html, note) {
    const p = document.getElementById("split-proof");
    if (html) { p.innerHTML = html; p.style.display = "block"; } else { p.style.display = "none"; }
    const n = document.getElementById("split-note");
    if (note) { n.textContent = note; n.style.display = "block"; } else { n.style.display = "none"; }
  },
  setUrl(id, url) {
    const el = document.getElementById(id);
    if (el) el.textContent = url;
  },
  setCursor(x, y, visible = true, ripple = 0) {
    const c = document.getElementById("cursor");
    c.style.opacity = visible ? "1" : "0";
    c.style.transform = "translate(" + Math.round(x) + "px," + Math.round(y) + "px)";
    const r = document.getElementById("ripple");
    if (ripple > 0) {
      r.style.opacity = String(1 - ripple);
      r.style.transform = "translate(" + Math.round(x) + "px," + Math.round(y) + "px) scale(" + (0.4 + ripple * 1.1).toFixed(2) + ")";
    } else {
      r.style.opacity = "0";
    }
  }
};
</script>
</body>
</html>`;
}

// Transparent PNG overlay with ONLY the rounded corner bezel frame around
// its box so FFmpeg can place real video cleanly underneath with smooth
// anti-aliased rounded corners.
export function buildBezelMaskHTML(box = PHONE_BOX) {
  return `<!DOCTYPE html>
<html><head><meta charset="utf-8"><style>
* { margin:0; padding:0; box-sizing:border-box; }
html, body { width:1920px; height:1080px; background:transparent; overflow:hidden; }
svg { display:block; width:1920px; height:1080px; }
</style></head><body>
<svg viewBox="0 0 1920 1080" xmlns="http://www.w3.org/2000/svg">
  <defs>
    <mask id="cutout">
      <rect width="1920" height="1080" fill="white" />
      <rect x="${box.x}" y="${box.y}" width="${box.w}" height="${box.h}" rx="${box.r}" ry="${box.r}" fill="black" />
    </mask>
  </defs>
  <!-- Bezel surround painted only over the outer phone frame region -->
  <rect x="${box.x - 14}" y="${box.y - 14}" width="${box.w + 28}" height="${box.h + 28}" rx="50" ry="50" fill="#141817" stroke="#44534c" stroke-width="3" mask="url(#cutout)" />
</svg>
</body></html>`;
}

export function buildCoverHTML({ title, badge, subtitle, shotDataUrl, tag1, tag2, fontUrl }) {
  return `<!DOCTYPE html>
<html><head><meta charset="utf-8"><style>
${fontUrl ? `@font-face { font-family: "Overpass Variable"; src: url("${fontUrl}") format("woff2"); font-weight: 100 900; font-display: block; }` : ""}
* { box-sizing: border-box; margin: 0; padding: 0; }
html, body {
  width: 1280px; height: 720px; overflow: hidden;
  font-family: "Overpass Variable", "Noto Sans", system-ui, sans-serif;
  background:
    linear-gradient(rgba(255,255,255,0.035) 1px, transparent 1px),
    linear-gradient(90deg, rgba(255,255,255,0.035) 1px, transparent 1px),
    radial-gradient(ellipse at 15% 10%, #195e46 0%, #0d3326 60%, #082018 100%);
  background-size: 40px 40px, 40px 40px, 100% 100%;
  color: #f4faf6;
}
.wrap {
  width: 1280px; height: 720px; padding: 48px 54px;
  display: grid; grid-template-columns: 510px 1fr; gap: 38px; align-items: center;
}
.left { display: flex; flex-direction: column; gap: 20px; }
.brand { display: flex; align-items: center; gap: 14px; }
.logo {
  width: 44px; height: 44px; border-radius: 11px;
  background: #175c43; border: 1.5px solid #359571; display: grid; place-items: center;
}
.brand-name { font-size: 24px; font-weight: 800; color: #ffffff; }
.badge {
  display: inline-flex; align-self: flex-start;
  padding: 6px 14px; border-radius: 999px;
  background: #ffc917; color: #14201b; font-size: 16px; font-weight: 800;
}
h1 { font-size: 44px; line-height: 1.12; font-weight: 800; letter-spacing: -0.02em; color: #fff; }
.sub { font-size: 21px; line-height: 1.42; color: #cde3d7; font-weight: 500; }
.tags { display: flex; gap: 10px; flex-wrap: wrap; margin-top: 4px; }
.tag {
  padding: 6px 12px; border-radius: 8px;
  background: rgba(255,255,255,0.1); border: 1px solid rgba(255,255,255,0.18);
  font-size: 15px; font-weight: 700; color: #e2f2e9;
}
.right {
  position: relative; border-radius: 16px; overflow: hidden;
  border: 2px solid rgba(255,255,255,0.22);
  box-shadow: 0 28px 65px rgba(0,0,0,0.55);
  background: #0d1613;
}
.right img { display: block; width: 100%; height: auto; }
.play {
  position: absolute; right: 20px; bottom: 20px;
  width: 62px; height: 62px; border-radius: 50%;
  background: #ffc917; color: #14201b;
  display: grid; place-items: center;
  box-shadow: 0 10px 28px rgba(0,0,0,0.45);
}
</style></head><body>
<div class="wrap">
  <div class="left">
    <div class="brand">
      <div class="logo">
        <svg width="26" height="26" viewBox="0 0 24 24" fill="none">
          <path d="M5 20L10.3 4h3.4L19 20h-3.1l-1.2-3.8H9.3L8.1 20H5Zm5.2-6.6h3.6L12 7.3l-1.8 6.1Z" fill="#ffc917"/>
        </svg>
      </div>
      <span class="brand-name">Groundcrew</span>
    </div>
    <span class="badge">${badge}</span>
    <h1>${title}</h1>
    <p class="sub">${subtitle}</p>
    <div class="tags">
      <span class="tag">${tag1}</span>
      <span class="tag">${tag2}</span>
    </div>
  </div>
  <div class="right">
    <img src="${shotDataUrl}" alt="Preview frame" />
    <div class="play">
      <svg width="26" height="26" viewBox="0 0 24 24" fill="#14201b"><path d="M8 5v14l11-7z"/></svg>
    </div>
  </div>
</div>
</body></html>`;
}
