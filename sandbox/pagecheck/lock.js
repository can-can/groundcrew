// Browser checks for GC-8: locked broker screens, passphrase setup & backoff,
// insecure HTTP guard, recovery code creation & restore, empty secret store,
// "Move the key off the disk" on Now, and Key of the store on Access.

const sampleWaits = [
  { key_id: "key-w1", program: "claude", since: "2026-12-09T07:59:50Z", label: { kind: "issue", issue: "DEMO-12", title: "Add the export button", agent: "Builder", workspace: "demo", platform: "multica" } },
  { key_id: "key-w2", program: "codex", since: "2026-12-09T07:59:52Z", label: { kind: "issue", issue: "DEMO-21", title: "Correct the text of the invoice", agent: "Ivy", workspace: "demo", platform: "multica" } },
  { key_id: "key-w3", program: "claude", since: "2026-12-09T07:59:55Z", label: { kind: "issue", issue: "DEMO-20", title: "Update the list of customers", agent: "Leo", workspace: "demo", platform: "multica" } },
];

function api(w, p, method, json, fail) {
  if (p === "/api/unlock/status" && method === "GET") {
    return { body: w.lock || { locked: false, mode: "mac_keychain", can_type_secret: true, waits: [] } };
  }
  if (p === "/api/unlock/passphrase" && method === "POST") {
    if (w.lock && w.lock.can_type_secret === false) return fail(403, "This address has no encryption (http).");
    const pp = (json().passphrase || "");
    if (pp === "correct-horse-battery-staple") {
      w.lock = { locked: false, mode: "passphrase", can_type_secret: true, waits: [] };
      return { body: { ok: true } };
    }
    w.lockFails = (w.lockFails || 0) + 1;
    if (w.lockFails < 3) {
      const left = 3 - w.lockFails;
      return { status: 401, body: { error: `This passphrase is not correct. ${left} more ${left === 1 ? "try" : "tries"} before a wait.`, attempts_left: left } };
    }
    return { status: 429, body: { error: "Too many wrong tries. Try again in 60 seconds.", retry_after_seconds: 60 } };
  }
  if (p === "/api/unlock/passphrase/setup" && method === "POST") {
    if (w.lock && w.lock.can_type_secret === false) return fail(403, "This address has no encryption (http).");
    const pp = (json().passphrase || "");
    if (pp.length < 12) return fail(400, "Use 12 characters or more.");
    w.lock = { locked: false, mode: "passphrase", can_type_secret: true, waits: [] };
    return { body: { ok: true, mode: "passphrase" } };
  }
  if (p === "/api/unlock/recovery" && method === "POST") {
    if (w.lock && w.lock.can_type_secret === false) return fail(403, "This address has no encryption (http).");
    const raw = (json().code || "").replace(/[^A-Za-z0-9]/g, "");
    if (raw.length < 26) return fail(400, "This code is not complete. It has 26 characters.");
    w.lock = { locked: false, mode: "mac_keychain", can_type_secret: true, waits: [] };
    return { body: { ok: true } };
  }
  if (p === "/api/unlock/recovery/make" && method === "POST") {
    w.storeExtra = { ...(w.storeExtra || {}), has_recovery: true, recovery_at: "2026-12-09T08:00:00Z", recovery_remind: false };
    return { body: { code: "K7QF-2MXW-9RTD-H4VP-6BNC-3YJA-8S", created_at: "2026-12-09T08:00:00Z" } };
  }
  if (p === "/api/unlock/recovery/dismiss" && method === "POST") {
    if (w.lock) w.lock.recovery_remind = false;
    return { status: 204 };
  }
  if (p === "/api/unlock/empty" && method === "POST") {
    if (!json().confirm) return fail(400, "Confirmation is required to empty the secret store.");
    w.lock = { locked: false, mode: "ephemeral", can_type_secret: true, waits: [] };
    return { body: { ok: true } };
  }
  return null;
}

async function checks({ world, check, expect, full, flat, cutBoxes, OUT }) {
  const two = [["1280", { width: 1280 }], ["390", { width: 390 }]];

  // Scenario 8: Waiting for key from this Mac (normal boot, < 60s), tasks show Waits.
  for (const [size, o] of two) {
    await check("gc8-lock-wait-" + size, "#now", {
      ...o,
      prep: x => {
        x.lock = {
          locked: true, mode: "mac_keychain", since: "2026-12-09T07:59:52Z",
          timed_out: false, can_type_secret: true, command: "groundcrew unlock",
          setup_command: "groundcrew unlock --setup", waits: sampleWaits,
        };
      },
    }, async (p, name) => {
      await p.waitForSelector("#lock-card");
      const t = await p.locator("#page").innerText();
      expect(t.includes("Groundcrew is locked"), name + ": locked heading");
      expect(t.includes("Waits for the key from this Mac"), name + ": waiting title");
      expect(t.includes("It opens by itself."), name + ": spinner text");
      expect(t.includes("Add the export button") && t.includes("Waits"), name + ": waiting tasks");
      if (o.width > 820) {
        expect((await flat(p.locator(".railfoot"))).includes("The broker is locked"), name + ": railfoot locked");
      }
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, name);
    });
  }

  // Scenario 9: Mac did not give the key after 1 minute -> shows command & recovery link.
  for (const [size, o] of two) {
    await check("gc8-lock-timeout-" + size, "#now", {
      ...o,
      prep: x => {
        x.lock = {
          locked: true, mode: "mac_keychain", since: "2026-12-09T07:58:00Z",
          timed_out: true, can_type_secret: true, command: "groundcrew unlock",
          setup_command: "groundcrew unlock --setup", waits: sampleWaits,
        };
      },
    }, async (p, name) => {
      await p.waitForSelector("#lock-card");
      const t = await p.locator("#lock-card").innerText();
      expect(t.includes("This Mac did not give the key"), name + ": timeout title");
      expect(t.includes("groundcrew unlock"), name + ": unlock command");
      expect(await p.locator("#use-recovery").isVisible(), name + ": recovery link visible");
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, name);
    });
  }

  // Scenario 10: Keychain refused -> explicit message about keychain & 30s silent retry.
  await check("gc8-lock-keychain-refused-1280", "#now", {
    width: 1280,
    prep: x => {
      x.lock = {
        locked: true, mode: "mac_keychain", since: "2026-12-09T07:59:45Z",
        timed_out: true, host_error: "keychain_refused",
        host_error_detail: "User interaction is not allowed.",
        can_type_secret: true, command: "groundcrew unlock", waits: sampleWaits,
      };
    },
  }, async (p, name) => {
    await p.waitForSelector("#lock-card");
    const t = await p.locator("#lock-card").innerText();
    expect(t.includes("The keychain refused") && t.includes("30 seconds"), name + ": keychain refused text");
    const cut = await cutBoxes(p);
    expect(!cut.length, name + ": cut: " + cut.join(", "));
    await full(p, name);
  });

  // Scenarios 11 & 12: Passphrase unlock, 3 wrong tries -> cooldown, then valid unlock.
  for (const [size, o] of two) {
    await check("gc8-lock-passphrase-" + size, "#now", {
      ...o,
      prep: x => {
        x.lockFails = 0;
        x.lock = {
          locked: true, mode: "passphrase", since: "2026-12-09T07:59:00Z",
          can_type_secret: true, command: "groundcrew unlock", waits: sampleWaits,
        };
      },
    }, async (p, name) => {
      await p.waitForSelector("#unlock-passphrase");
      await full(p, name);
      // 3 wrong attempts trigger 60s wait.
      for (const [wrong, expectTxt] of [
        ["wrong-1", "2 more tries"],
        ["wrong-2", "1 more try"],
        ["wrong-3", "Too many wrong tries. Try again in"],
      ]) {
        await p.fill("#unlock-passphrase", wrong);
        await p.click("#unlock-submit");
        await p.waitForSelector("#unlock-error");
        expect((await p.innerText("#unlock-error")).includes(expectTxt), name + ": " + expectTxt);
      }
      expect(await p.locator("#unlock-passphrase").isDisabled(), name + ": input disabled during cooldown");
      if (size === "1280") await full(p, "gc8-lock-passphrase-cooldown-1280");
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
    });
  }

  // Scenario 11 (happy path): Valid passphrase unlocks and enters Now.
  await check("gc8-lock-passphrase-unlock-1280", "#now", {
    width: 1280,
    prep: x => {
      x.lock = {
        locked: true, mode: "passphrase", since: "2026-12-09T07:59:00Z",
        can_type_secret: true, command: "groundcrew unlock", waits: sampleWaits,
      };
    },
  }, async (p, name) => {
    await p.waitForSelector("#unlock-passphrase");
    await p.fill("#unlock-passphrase", "correct-horse-battery-staple");
    await p.click("#unlock-submit");
    await p.waitForSelector(".apron");
    expect(!(await p.locator("#page").innerText()).includes("Groundcrew is locked"), name + ": unlocked to Now");
  });

  // Scenario 13: Plain HTTP on phone (can_type_secret=false) -> no password input, shows terminal command.
  await check("gc8-lock-http-390", "#now", {
    width: 390,
    prep: x => {
      x.lock = {
        locked: true, mode: "passphrase", since: "2026-12-09T07:59:00Z",
        can_type_secret: false, command: "groundcrew unlock", waits: sampleWaits,
      };
    },
  }, async (p, name) => {
    await p.waitForSelector("#lock-card");
    const t = await p.locator("#lock-card").innerText();
    expect(t.includes("Unlock on the computer itself"), name + ": insecure http heading");
    expect(t.includes("groundcrew unlock"), name + ": shows terminal command");
    expect(await p.locator("#lock-card input").count() === 0, name + ": no secret input over plain HTTP");
    const cut = await cutBoxes(p);
    expect(!cut.length, name + ": cut: " + cut.join(", "));
    await full(p, name);
  });

  // Scenario 14: First-time passphrase setup (< 12 chars rejected, >= 12 chars succeeds).
  for (const [size, o] of two) {
    await check("gc8-passphrase-setup-" + size, "#now", {
      ...o,
      onboarding: true,
      prep: x => {
        x.lock = {
          locked: true, needs_setup: true, mode: "needs_setup",
          can_type_secret: true, setup_command: "groundcrew unlock --setup", waits: [],
        };
      },
    }, async (p, name) => {
      await p.waitForSelector("#setup-passphrase");
      await p.fill("#setup-passphrase", "too-short");
      await p.click("#setup-passphrase-submit");
      await p.waitForSelector("#setup-passphrase-error");
      expect((await p.innerText("#setup-passphrase-error")).includes("12 characters"), name + ": short passphrase error");
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, name);
      await p.fill("#setup-passphrase", "correct-horse-battery-staple");
      await p.click("#setup-passphrase-submit");
      await p.waitForSelector(".apron");
    });
  }

  // Scenarios 17 & 18: Recovery code form -> incomplete check -> I have no code -> empty secret store.
  for (const [size, o] of two) {
    await check("gc8-lock-recovery-empty-" + size, "#now", {
      ...o,
      prep: x => {
        x.lock = {
          locked: true, mode: "passphrase", since: "2026-12-09T07:59:00Z",
          can_type_secret: true, has_recovery: true, command: "groundcrew unlock", waits: sampleWaits,
        };
      },
    }, async (p, name) => {
      await p.waitForSelector("#use-recovery");
      await p.click("#use-recovery");
      await p.waitForSelector("#unlock-recovery");
      await p.fill("#unlock-recovery", "ABCD-1234");
      await p.click("#recovery-submit");
      await p.waitForSelector("#recovery-error");
      expect((await p.innerText("#recovery-error")).includes("26 characters"), name + ": incomplete code error");
      if (size === "1280") await full(p, "gc8-lock-recovery-1280");
      // Click "I have no code" -> empty secret store confirmation.
      await p.click("#no-recovery");
      await p.waitForSelector("#empty-store");
      const t = await p.locator("#lock-card").innerText();
      expect(t.includes("Goes away") && t.includes("Stays"), name + ": lists what goes away and stays");
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, "gc8-lock-empty-" + size);
      // Two-step confirmation: first click arms, second click empties.
      await p.click("#empty-store");
      expect(await p.innerText("#empty-store") === "Yes, empty it", name + ": second confirm button");
      await p.click("#empty-store");
      await p.waitForSelector(".apron");
      expect(world().calls.some(c => c.startsWith("/api/unlock/empty ")), name + ": called /api/unlock/empty");
    });
  }

  // Scenario 3: Now page "Move the key off the disk" (after portal update) + one-time recovery reminder.
  for (const [size, o] of two) {
    await check("gc8-now-move-key-" + size, "#now", {
      ...o,
      prep: x => {
        x.lock = {
          locked: false, mode: "disk", on_disk: true, can_type_secret: true,
          setup_command: "groundcrew unlock --setup", recovery_remind: true, has_recovery: false, waits: [],
        };
      },
    }, async (p, name) => {
      await p.waitForSelector("#open-move-key");
      expect(await p.locator("#recovery-remind").isVisible(), name + ": recovery remind banner visible");
      await p.click("#open-move-key");
      await p.waitForSelector("#copy-move-key");
      expect((await p.locator(".needs").innerText()).includes("groundcrew unlock --setup"), name + ": shows unlock --setup");
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, name);
    });
  }

  // A repository, also in a container: the command works only in its folder.
  for (const [size, o] of two) {
    const lock = { locked: false, mode: "disk", on_disk: true, can_type_secret: true, setup_command: "sh scripts/groundcrew unlock --setup", waits: [] };
    await check("gc32-now-move-key-" + size, "#now", { ...o, prep: x => { x.lock = lock; } }, async (p, name) => {
      await p.click("#open-move-key");
      const t = await p.locator(".needs").innerText();
      expect(t.includes("sh scripts/groundcrew unlock --setup"), name + ": the command");
      expect(t.includes("runs Groundcrew, in the Groundcrew folder."), name + ": the folder");
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, name);
    });
  }

  // After the owner emptied the store on a computer with no unlock service, and after a move that stopped.
  for (const [id, mode, on_disk, title] of [["save-key", "ephemeral", false, "Save the key of the secret store"], ["old-keys", "passphrase", true, "Delete the old key files"]]) {
    await check("gc8-now-" + id + "-390", "#now", {
      width: 390,
      prep: x => { x.lock = { locked: false, mode, on_disk, can_type_secret: true, setup_command: "groundcrew unlock --setup", waits: [] }; },
    }, async (p, name) => {
      await p.waitForSelector("#open-move-key");
      expect((await p.locator(".needs").innerText()).includes(title), name + ": title");
      const off = await p.evaluate(() => {
        const mid = e => { const r = e.getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; };
        const m = document.querySelector(".needs .mark"), a = mid(m), b = mid(m.querySelector("svg"));
        return Math.max(Math.abs(a[0] - b[0]), Math.abs(a[1] - b[1]));
      });
      expect(off < 1, name + ": the icon is " + off + " px from the middle of its circle");
      const cut = await cutBoxes(p);
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, name);
      await p.click("#open-move-key");
      expect(await p.locator("#move-key-passphrase").count() === (mode === "ephemeral" ? 1 : 0), name + ": passphrase offer");
    });
  }

  // Access page: Key of the store (Automatic) + Recovery code creation (shown once) + I saved it.
  for (const [size, o] of two) {
    await check("gc8-access-store-" + size, "#access", {
      ...o,
      prep: x => {
        x.storeExtra = {
          key_mode: "mac_keychain",
          key_place: "In the keychain of this Mac. After a restart, Groundcrew opens the store by itself.",
          key_tag: "Automatic",
          has_recovery: false,
          can_type_secret: true,
        };
      },
    }, async (p, name) => {
      await p.waitForSelector("#make-recovery");
      const sec = p.locator("section", { has: p.locator("h2", { hasText: /^Secret store$/ }) });
      const secText = await sec.innerText();
      expect(secText.includes("Key of the store") && secText.includes("Automatic"), name + ": key custody row");
      if (size === "1280") await full(p, "gc8-access-store-1280");
      await p.click("#make-recovery");
      await p.waitForSelector("#recovery-saved");
      expect((await p.locator("#recovery-row").innerText()).includes("K7QF-2MXW-9RTD-H4VP-6BNC-3YJA-8S"), name + ": shows one-time code");
      const cut = await sec.evaluate(root => [...root.querySelectorAll("*")].filter(e => !e.closest(".cmd") && getComputedStyle(e).display !== "inline" && (e.scrollWidth > e.clientWidth + 1 || e.getBoundingClientRect().right > innerWidth)).map(e => e.tagName + "." + e.className));
      expect(!cut.length, name + ": cut: " + cut.join(", "));
      await full(p, "gc8-access-recovery-" + size);
      await p.click("#recovery-saved");
      await p.waitForSelector("#make-recovery");
      expect((await p.locator("#make-recovery").innerText()) === "Make a new code", name + ": after saved shows Make a new code");
    });
  }
}

module.exports = { api, checks };
