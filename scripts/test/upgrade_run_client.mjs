// Minimal gc-run.v2 client for scripts/test/install_real.sh upgrade tests.
// Uses only Node built-ins (http, net, crypto, fs). Starts one local run,
// keeps the WebSocket stream open across broker restarts/rollbacks, writes
// state updates to STATE_FILE, and stops the run cleanly on SIGTERM.
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import net from "node:net";

const brokerURL = process.env.BROKER_URL || "http://broker:8090";
const token = fs.readFileSync(process.env.TOKEN_FILE || "/tok", "utf8").trim();
const stateFile = process.env.STATE_FILE || "/state/client.json";
const program = process.env.RUN_PROGRAM || "claude";
const argv = JSON.parse(process.env.RUN_ARGV || '["mcp","serve"]');
const cwd = process.env.RUN_CWD || "/work/ws/local/upgrade-test";

let runID = "";
let stdoutPos = 0;
let stderrPos = 0;
let connects = 0;
let stopping = false;
let exited = false;
let exitCode = null;
let activeSock = null;

function writeState(status, extra = {}) {
  const data = { status, run_id: runID, connects, stdout: stdoutPos, stderr: stderrPos, exited, exit_code: exitCode, ...extra };
  fs.writeFileSync(stateFile + ".tmp", JSON.stringify(data) + "\n");
  fs.renameSync(stateFile + ".tmp", stateFile);
}

function postJSON(path, body) {
  return new Promise((resolve, reject) => {
    const u = new URL(path, brokerURL);
    const payload = Buffer.from(JSON.stringify(body));
    const req = http.request(
      {
        hostname: u.hostname,
        port: u.port || 80,
        path: u.pathname + u.search,
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Content-Length": payload.length,
          "X-GC-Token": token,
        },
        timeout: 60000,
      },
      (res) => {
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () => {
          const text = Buffer.concat(chunks).toString("utf8");
          if (res.statusCode < 200 || res.statusCode >= 300) {
            reject(new Error(`HTTP ${res.statusCode}: ${text.trim()}`));
          } else {
            resolve(JSON.parse(text));
          }
        });
      },
    );
    req.on("error", reject);
    req.on("timeout", () => req.destroy(new Error("request timeout")));
    req.end(payload);
  });
}

function sendFrame(sock, opcode, payload) {
  const data = Buffer.isBuffer(payload) ? payload : Buffer.from(payload);
  const mask = crypto.randomBytes(4);
  let header;
  if (data.length < 126) {
    header = Buffer.alloc(2);
    header[0] = 0x80 | opcode;
    header[1] = 0x80 | data.length;
  } else if (data.length < 65536) {
    header = Buffer.alloc(4);
    header[0] = 0x80 | opcode;
    header[1] = 0x80 | 126;
    header.writeUInt16BE(data.length, 2);
  } else {
    header = Buffer.alloc(10);
    header[0] = 0x80 | opcode;
    header[1] = 0x80 | 127;
    header.writeBigUInt64BE(BigInt(data.length), 2);
  }
  const masked = Buffer.alloc(data.length);
  for (let i = 0; i < data.length; i++) masked[i] = data[i] ^ mask[i & 3];
  sock.write(Buffer.concat([header, mask, masked]));
}

function sendSignalTerm() {
  stopping = true;
  if (activeSock && !activeSock.destroyed) {
    try {
      sendFrame(activeSock, 0x01, JSON.stringify({ type: "signal", signal: "SIGTERM" }));
    } catch {}
  }
}

process.on("SIGTERM", sendSignalTerm);
process.on("SIGINT", sendSignalTerm);

function connectOnce() {
  return new Promise((resolve) => {
    const u = new URL(`/v1/runs/${encodeURIComponent(runID)}/stream?stdout=${stdoutPos}&stderr=${stderrPos}`, brokerURL);
    const key = crypto.randomBytes(16).toString("base64");
    const sock = net.createConnection({ host: u.hostname, port: Number(u.port || 80) });
    let buf = Buffer.alloc(0);
    let upgraded = false;
    let settled = false;
    let pingTimer = null;

    const done = (result) => {
      if (settled) return;
      settled = true;
      if (pingTimer) clearInterval(pingTimer);
      if (activeSock === sock) activeSock = null;
      try { sock.destroy(); } catch {}
      resolve(result);
    };

    sock.setTimeout(30000, () => {
      if (!upgraded) done({ retry: true, err: "handshake timeout" });
    });

    sock.on("connect", () => {
      sock.write(
        `GET ${u.pathname}${u.search} HTTP/1.1\r\n` +
        `Host: ${u.host}\r\n` +
        `Upgrade: websocket\r\n` +
        `Connection: Upgrade\r\n` +
        `Sec-WebSocket-Key: ${key}\r\n` +
        `Sec-WebSocket-Version: 13\r\n` +
        `Sec-WebSocket-Protocol: gc-run.v2\r\n` +
        `X-GC-Token: ${token}\r\n\r\n`,
      );
    });

    sock.on("data", (chunk) => {
      buf = Buffer.concat([buf, chunk]);
      if (!upgraded) {
        const idx = buf.indexOf("\r\n\r\n");
        if (idx === -1) return;
        const head = buf.subarray(0, idx).toString("utf8");
        buf = buf.subarray(idx + 4);
        const firstLine = head.split("\r\n")[0] || "";
        if (!firstLine.includes(" 101 ")) {
          const code = Number(firstLine.split(" ")[1] || 0);
          return done({ retry: code !== 404 && code !== 410, status: code, err: firstLine });
        }
        upgraded = true;
        sock.setTimeout(0);
        activeSock = sock;
        connects += 1;
        writeState("connected");
        pingTimer = setInterval(() => {
          if (!sock.destroyed) {
            try { sendFrame(sock, 0x09, Buffer.alloc(0)); } catch {}
          }
        }, 10000);
        if (stopping) sendSignalTerm();
      }

      while (buf.length >= 2) {
        const b0 = buf[0];
        const b1 = buf[1];
        const opcode = b0 & 0x0f;
        const masked = (b1 & 0x80) !== 0;
        let len = b1 & 0x7f;
        let off = 2;
        if (len === 126) {
          if (buf.length < 4) return;
          len = buf.readUInt16BE(2);
          off = 4;
        } else if (len === 127) {
          if (buf.length < 10) return;
          len = Number(buf.readBigUInt64BE(2));
          off = 10;
        }
        const need = off + (masked ? 4 : 0) + len;
        if (buf.length < need) return;
        let payload = buf.subarray(off + (masked ? 4 : 0), need);
        if (masked) {
          const mask = buf.subarray(off, off + 4);
          payload = Buffer.from(payload);
          for (let i = 0; i < payload.length; i++) payload[i] ^= mask[i & 3];
        }
        buf = buf.subarray(need);

        if (opcode === 0x08) {
          return done({ retry: !exited });
        }
        if (opcode === 0x09) {
          try { sendFrame(sock, 0x0a, payload); } catch {}
          continue;
        }
        if (opcode === 0x02 && payload.length >= 1) {
          if (payload[0] === 0x01) stdoutPos += payload.length - 1;
          else if (payload[0] === 0x02) stderrPos += payload.length - 1;
          try { sendFrame(sock, 0x01, JSON.stringify({ type: "ack", stdout: stdoutPos, stderr: stderrPos })); } catch {}
          continue;
        }
        if (opcode === 0x01) {
          let msg;
          try { msg = JSON.parse(payload.toString("utf8")); } catch { continue; }
          if (msg.type === "connected") {
            writeState("streaming");
          } else if (msg.type === "exit") {
            exited = true;
            exitCode = typeof msg.exit_code === "number" ? msg.exit_code : 0;
            try { sendFrame(sock, 0x01, JSON.stringify({ type: "exit_ack", stdout: stdoutPos, stderr: stderrPos })); } catch {}
            writeState("exited");
            return done({ retry: false });
          }
        }
      }
    });

    sock.on("error", (err) => done({ retry: !exited, err: err.message }));
    sock.on("close", () => done({ retry: !exited }));
  });
}

async function main() {
  writeState("starting");
  const resp = await postJSON("/v1/runs", {
    key: {
      platform: "local",
      workspace_id: "local",
      agent_id: "upgrade-test",
      kind: "task",
      parent_id: process.env.RUN_TASK || "upgrade-test",
    },
    program,
    argv,
    cwd,
    paths: [cwd],
  });
  runID = resp.run_id;
  if (!runID) throw new Error("missing run_id");
  writeState("created");

  const deadline = Date.now() + 10 * 60 * 1000;
  while (!exited && Date.now() < deadline) {
    const res = await connectOnce();
    if (exited) break;
    if (!res.retry) {
      writeState("lost", { error: res.err || `status ${res.status}` });
      process.exit(1);
    }
    writeState("reconnecting", { error: res.err || "" });
    await new Promise((r) => setTimeout(r, 1000));
  }
  if (!exited) {
    writeState("timeout");
    process.exit(1);
  }
}

main().catch((err) => {
  writeState("failed", { error: err.message });
  console.error(err.message);
  process.exit(1);
});
