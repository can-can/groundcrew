// apron.ts moves the picture of the onboarding. A screen tells what must be there (a
// Scene), and Apron goes there from what is there now: a reload, the button Back and a fast
// person give any order of scenes. An animation never holds a screen. When the person
// wants less motion, each thing goes to its place at once.

/** Van is a connected service. */
export interface Van {
  id: string;
  letter: string;
  colour: string;
  /** An agent can also change data: the lights on the line go both ways. */
  writes: boolean;
}
export interface Scene {
  /** What the camera looks at. depart: the plane takes off. far: the complete apron. */
  view:
    | "welcome"
    | "stand"
    | "fuel"
    | "cargo"
    | "task"
    | "work"
    | "depart"
    | "far"
    | "yard"
    | "van"
    | "all"
    | "hangar"
    | "fault";
  /** One lamp for each check of this computer, and the one with a fault (-1: none). */
  lamps: boolean[];
  bad: number;
  /** The program that signed in, or signs in now. It gives the plane its colour. */
  program: string;
  /** The fuel truck is the sign-in: it comes, and the hose connects when the sign-in is good. */
  fuel: boolean;
  hose: boolean;
  /** The bags are the repositories. loads: they go into the plane now. */
  cargo: boolean;
  loads: boolean;
  /** The connected services, and the one that the person connects now. */
  vans: Van[];
  guest: Van | null;
  /** The Mac is connected. */
  door: boolean;
}

export const centre: [number, number] = [1000, 600];
export const taxiway = 1040;
export const bays = [0, 1, 2, 3, 4].map((i) => 700 + i * 118);
export const lampPlaces = [
  [775, 330],
  [1225, 330],
  [775, 870],
  [1225, 870],
  [1000, 300],
] as const;

const [X, Y] = centre;
const away = -3000; // where a thing waits that is not in the picture
const fins: Record<string, string> = { claude: "#d9480f", codex: "#0f8a6a" };

const paths = {
  planeIn: `M-420 ${taxiway}H870Q${X} ${taxiway} ${X} 910V${Y}`,
  push: `M${X} ${Y}V900Q${X} ${taxiway} 860 ${taxiway}H740`,
  takeOff: `M740 ${taxiway}H3500`,
  fuelIn: "M2060 905H1420Q1310 905 1310 795V560Q1310 470 1220 470H1180",
  fuelOut: "M1180 470H1250Q1340 470 1340 560V800Q1340 905 1450 905H2100",
  beltIn: "M-60 910H520Q640 910 680 800Q716 697 800 697H908",
  beltOut: "M908 697H800Q716 697 680 800Q640 910 520 910H-80",
  cartsIn: "M-300 910H480Q600 910 640 800Q676 697 720 697H766",
  cartsOut: "M766 697H720Q676 697 640 800Q600 910 480 910H-320",
  tugIn: "M1000 -60V368",
};
/** The place of the camera for each view: x, y, how near, and how fast it goes there. */
const looks: Record<Exclude<Scene["view"], "depart">, [number, number, number, number]> = {
  welcome: [X - 40, 640, 0.74, 1.3],
  stand: [X + 20, 570, 0.98, 2.6],
  fuel: [1080, 540, 1.28, 1.8],
  cargo: [910, 690, 1.24, 1.8],
  task: [X, 610, 0.98, 2.6],
  work: [X, 610, 0.92, 2.6],
  far: [1060, 410, 0.455, 1.4],
  yard: [790, 40, 0.78, 1.7],
  van: [730, 30, 0.8, 1.7],
  all: [930, 240, 0.58, 1.7],
  hangar: [1775, 60, 0.95, 1.7],
  fault: [X, 560, 0.8, 2.6],
};
/** The views with the plane on its stand. */
const onStand = ["welcome", "stand", "fuel", "cargo", "task", "work", "fault"];

type Job = (t: number, dt: number) => boolean;
interface Drive {
  /** The turn of the thing against its way: 180 goes backwards. */
  turn?: number;
  ease?: (k: number) => number;
  each?: (k: number, x: number, y: number) => void;
}
const slow = (k: number) => 1 - (1 - k) ** 2.6;
const both = (k: number) => (k < 0.5 ? 2 * k * k : 1 - (2 - 2 * k) ** 2 / 2);
const fast = (k: number) => k ** 2;

export class Apron {
  #svg: SVGSVGElement;
  #parts = new Map<string, SVGElement>();
  #still = window.matchMedia("(prefers-reduced-motion: reduce)");
  #size: ResizeObserver;

  // One clock for all moves. It stops when nothing moves.
  #jobs = new Set<Job>();
  #frame = 0;
  #before = 0;

  #camera = { x: X, y: Y, z: 1 };
  #goal = { x: X, y: Y, z: 1, speed: 2.6 };
  #cameraJob: Job | null = null;
  #room = { cx: 0, cy: 0, w: 1, h: 1 };

  /** The last drive of each thing: a new one stops the one before. */
  #drives: Record<string, symbol> = {};
  #plane = { x: X, y: away, a: 0 };
  #has = { plane: false, fuel: false, cargo: false };
  #bays = new Map<string, number>();
  /** The number of the present scene: a longer move stops when it changes. */
  #turn = 0;
  #last = "";

  constructor(svg: SVGSVGElement) {
    this.#svg = svg;
    for (const e of svg.querySelectorAll<SVGElement>("[data-part]")) this.#parts.set(e.dataset.part || "", e);
    this.#hideAll();
    this.#putPlane(X, away, 0);
    for (const i of bays.keys()) this.#put(`van${i}`, X, away, 0);
    this.#measure();
    this.#size = new ResizeObserver(() => {
      this.#measure();
      this.#aim();
    });
    this.#size.observe(svg);
  }
  close() {
    this.#turn++;
    this.#jobs.clear();
    cancelAnimationFrame(this.#frame);
    this.#size.disconnect();
  }

  show(s: Scene) {
    const key = JSON.stringify(s);
    if (key === this.#last) return;
    const first = !this.#last;
    this.#last = key;
    const turn = ++this.#turn;
    const ground = onStand.includes(s.view);
    this.#lamps(s, ground);
    this.#light(s);
    this.#mark("door", "lit", s.door);
    this.#yard(s);
    this.#part("plane").style.setProperty("--of", fins[s.program] || "");

    if (s.view === "depart") {
      if (this.#has.plane) return void this.#depart(turn);
      this.#clear();
      return this.#look(...looks.far);
    }
    // A plane that is in the air continues when the person goes on to the next screen.
    const flies = s.view === "far" && this.#lift > 0;
    if (!ground && !flies) this.#clear();
    else if (flies) this.#hideAll();
    else if (!this.#has.plane) {
      if (first && s.view === "welcome") void this.#arrive();
      else this.#park();
    } else if (this.#drives.push) this.#park(); // the person came back during the take-off
    this.#service(s, first);
    const [x, y, z, speed] = looks[s.view];
    if (first) Object.assign(this.#camera, s.view === "welcome" ? { x, y, z: z * 0.92 } : { x, y, z });
    this.#look(x, y, z, speed);
  }

  // ---- What is there ----

  #lamps(s: Scene, on: boolean) {
    for (const i of lampPlaces.keys()) {
      this.#mark(`lamp${i}`, "on", on && (s.lamps[i] || i === s.bad));
      this.#mark(`lamp${i}`, "bad", on && i === s.bad);
    }
    this.#mark("taxi", "on", on);
  }
  #light({ view, lamps }: Scene) {
    const day = view === "depart" || view === "far";
    const ground = onStand.includes(view);
    const night = view === "fault" ? 0.3 : ground ? 0.1 * lamps.filter((on) => !on).length : 0;
    this.#part("night").style.opacity = String(night);
    this.#part("dusk").style.opacity = ground ? "1" : "0";
    this.#part("dawn").style.opacity = day ? "1" : ground ? "0" : "0.4";
  }
  /** #service brings the vehicles of the plane, and takes away those that must not be there. */
  #service(s: Scene, first: boolean) {
    const works = s.view === "work";
    if (s.fuel !== this.#has.fuel) {
      this.#has.fuel = s.fuel;
      if (s.fuel) void this.#drive("fuel", paths.fuelIn, first ? 0 : 2600);
      else this.#leave("fuel", paths.fuelOut, 2400);
    }
    if (s.cargo !== this.#has.cargo) {
      this.#has.cargo = s.cargo;
      if (s.cargo) {
        void this.#drive("belt", paths.beltIn, first ? 0 : 2500);
        void this.#drive("carts", paths.cartsIn, first ? 0 : 2900);
      } else this.#cargoLeaves();
    }
    this.#mark("hose", "on", s.hose);
    this.#mark("hose", "flows", s.hose && (works || s.view === "fuel"));
    this.#mark("cargo", "loads", s.cargo && (works || s.loads));
    this.#mark("stand2", "on", works);
    for (const v of ["fuel", "belt", "carts"]) this.#mark(v, "busy", works);
  }
  #cargoLeaves() {
    this.#leave("belt", paths.beltOut, 2600, 180);
    this.#leave("carts", paths.cartsOut, 2400, 180);
  }
  /** #yard gives each service a bay. The line to the tower is there when the service is connected. */
  #yard({ vans, guest }: Scene) {
    const wanted = [...(guest ? [guest] : []), ...vans.filter((v) => v.id !== guest?.id)].slice(0, bays.length);
    for (const [id, i] of this.#bays) {
      if (wanted.some((v) => v.id === id)) continue;
      this.#bays.delete(id);
      const x = bays[i];
      this.#leave(`van${i}`, `M${x} 60V130Q${x} 189 ${x + 60} 189H2050`, 1700, 180);
    }
    const lines = bays.map(() => ({ on: false, writes: false }));
    for (const v of wanted) {
      let i = this.#bays.get(v.id);
      if (i === undefined) {
        const used = [...this.#bays.values()];
        i = bays.findIndex((_, n) => !used.includes(n));
        this.#bays.set(v.id, i);
        const e = this.#part(`van${i}`);
        const roof = e.querySelector<SVGElement>("[data-of=roof]");
        const letter = e.querySelector("[data-of=letter]");
        if (roof) roof.style.fill = v.colour;
        if (letter) letter.textContent = v.letter;
        const x = bays[i];
        const drives = v === guest;
        void this.#drive(`van${i}`, `M2050 189H${x + 60}Q${x} 189 ${x} 130V60`, drives ? 2300 : 0);
      }
      if (vans.some((x) => x.id === v.id)) lines[i] = { on: true, writes: v.writes };
    }
    for (const [i, l] of lines.entries()) {
      this.#mark(`line${i}`, "on", l.on);
      this.#mark(`line${i}`, "writes", l.writes);
    }
    this.#mark(
      "trunk",
      "on",
      lines.some((l) => l.on),
    );
    this.#mark(
      "trunk",
      "writes",
      lines.some((l) => l.writes),
    );
  }
  #hideAll() {
    for (const v of ["fuel", "belt", "carts", "tug", "guide"]) this.#put(v, X, away, 0);
  }
  /** #clear takes the plane and its vehicles out of the picture at once. */
  #clear() {
    this.#drives = Object.fromEntries(Object.entries(this.#drives).filter(([id]) => id.startsWith("van")));
    this.#has = { plane: false, fuel: false, cargo: false };
    this.#lift = 0;
    this.#putPlane(X, away, 0);
    this.#hideAll();
    this.#mark("hose", "on", false);
    this.#mark("cargo", "loads", false);
    this.#mark("stand2", "on", false);
  }
  #park() {
    delete this.#drives.plane;
    delete this.#drives.push;
    this.#lift = 0;
    this.#put("tug", X, away, 180);
    this.#putPlane(X, Y, 0);
    this.#has.plane = true;
  }

  // ---- The two longer moves ----

  async #arrive() {
    this.#has.plane = true;
    this.#put("guide", X, 322, 0);
    const wave = this.#run((t) => {
      this.#part("wands").setAttribute("transform", `rotate(${Math.sin(t / 170) * 13})`);
      return true;
    });
    const good = await this.#drive("plane", paths.planeIn, 4200);
    this.#jobs.delete(wave);
    this.#part("wands").removeAttribute("transform");
    if (good) await this.#drive("guide", `M${X} 322H${X + 90}V120`, 1500, { ease: both });
    this.#put("guide", X, away, 0);
  }
  async #depart(turn: number) {
    const mine = () => turn === this.#turn;
    this.#mark("hose", "on", false);
    this.#mark("cargo", "loads", false);
    this.#mark("stand2", "on", false);
    if (this.#still.matches) {
      this.#clear();
      return this.#look(...looks.far);
    }
    if (this.#has.fuel) this.#leave("fuel", paths.fuelOut, 2400);
    if (this.#has.cargo) this.#cargoLeaves();
    this.#has.fuel = false;
    this.#has.cargo = false;
    this.#look(X, 700, 0.86, 1.7);
    const pushed = Symbol("push");
    this.#drives.push = pushed;
    if (!(await this.#drive("tug", paths.tugIn, 1000)) || !mine()) return;
    this.#run(() => {
      if (this.#drives.push !== pushed) return false;
      const { x, y, a } = this.#plane;
      const r = (a * Math.PI) / 180;
      this.#put("tug", x + Math.sin(r) * 232, y - Math.cos(r) * 232, a + 180);
      return true;
    });
    this.#look(930, 860, 0.92, 1.5);
    if (!(await this.#drive("plane", paths.push, 2400, { turn: 180, ease: both })) || !mine()) return;
    delete this.#drives.push;
    const { x, y } = this.#plane;
    this.#leave("tug", `M${x + 232} ${y}Q${x + 232} 880 ${x + 330} 860H2200`, 2600);
    await new Promise((done) => window.setTimeout(done, 500));
    if (!mine()) return;
    let follows = true;
    const gone = await this.#drive("plane", paths.takeOff, 5000, {
      ease: fast,
      each: (k, px, py) => {
        this.#lift = Math.min(1, Math.max(0, (k - 0.3) / 0.7));
        if (!follows) return;
        follows = px < 2350;
        if (follows) this.#look(px + 90, py - 70, 0.92, 5.5);
        else this.#look(1060, 410, 0.455, 1.25);
      },
    });
    this.#lift = 0;
    if (gone) this.#has.plane = false;
  }
  /** How high the plane is, from 0 to 1. */
  #lift = 0;

  // ---- The tools ----

  #part(name: string): SVGElement {
    const e = this.#parts.get(name);
    if (!e) throw new Error(`the picture has no part ${name}`);
    return e;
  }
  #mark = (name: string, word: string, on: boolean) => this.#part(name).classList.toggle(word, on);
  #put = (name: string, x: number, y: number, a: number) =>
    this.#part(name).setAttribute("transform", `translate(${x} ${y}) rotate(${a})`);
  #putPlane(x: number, y: number, a: number) {
    this.#plane = { x, y, a };
    const up = this.#lift;
    const shadow = this.#part("shadow");
    shadow.setAttribute(
      "transform",
      `translate(${x + 18 + up * 150} ${y + 22 + up * 210}) rotate(${a}) scale(${2 - up * 0.5})`,
    );
    shadow.setAttribute("opacity", String(1 - up * 0.75));
    this.#part("plane").setAttribute("transform", `translate(${x} ${y}) rotate(${a}) scale(${2 + up * 0.9})`);
  }

  #run(job: Job): Job {
    this.#jobs.add(job);
    if (!this.#frame) {
      this.#before = performance.now();
      this.#frame = requestAnimationFrame(this.#beat);
    }
    return job;
  }
  #beat = (t: number) => {
    const dt = Math.min(0.05, (t - this.#before) / 1000 || 0.016);
    this.#before = t;
    for (const job of [...this.#jobs]) if (!job(t, dt)) this.#jobs.delete(job);
    this.#frame = this.#jobs.size ? requestAnimationFrame(this.#beat) : 0;
  };

  /** #drive moves a thing along a path. It gives false when a newer drive of the thing came. */
  #drive(name: string, d: string, ms: number, { turn = 0, ease = slow, each }: Drive = {}): Promise<boolean> {
    const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
    path.setAttribute("d", d);
    const length = path.getTotalLength();
    const me = Symbol(name);
    this.#drives[name] = me;
    const at = (k: number) => {
      const way = k * length;
      const { x, y } = path.getPointAtLength(way);
      const a = path.getPointAtLength(Math.max(0, way - 2));
      const b = path.getPointAtLength(Math.min(length, way + 2));
      const angle = (Math.atan2(b.y - a.y, b.x - a.x) * 180) / Math.PI + 90 + turn;
      each?.(k, x, y);
      if (name === "plane") this.#putPlane(x, y, angle);
      else this.#put(name, x, y, name === "guide" ? 0 : angle);
    };
    if (!ms || this.#still.matches) {
      at(1);
      return Promise.resolve(true);
    }
    return new Promise((done) => {
      let from = 0;
      at(0);
      this.#run((t) => {
        if (this.#drives[name] !== me) {
          done(false);
          return false;
        }
        from = from || t;
        const k = Math.min(1, (t - from) / ms);
        at(ease(k));
        if (k >= 1) done(true);
        return k < 1;
      });
    });
  }
  #leave(name: string, d: string, ms: number, turn = 0) {
    void this.#drive(name, d, ms, { ease: both, turn }).then((good) => good && this.#put(name, X, away, 0));
  }

  /** #measure finds the free part of the picture: next to the sheet, or above it on a phone. */
  #measure() {
    const all = this.#svg.getBoundingClientRect();
    const sheet = this.#svg.parentElement?.querySelector("[data-sheet]")?.getBoundingClientRect();
    const w = all.width;
    const h = all.height;
    if (!sheet) this.#room = { cx: w / 2, cy: h / 2, w, h };
    else if (sheet.width >= w - 2) this.#room = { cx: w / 2, cy: (h - sheet.height) / 2, w, h: h - sheet.height };
    else {
      const left = sheet.right - all.left;
      this.#room = { cx: (left + w) / 2, cy: h / 2, w: w - left, h };
    }
  }
  #aim() {
    const { cx, cy, w, h } = this.#room;
    const { x, y, z } = this.#camera;
    const size = Math.min(w / 760, h / 700) * z;
    this.#part("camera").setAttribute("transform", `translate(${cx} ${cy}) scale(${size}) translate(${-x} ${-y})`);
  }
  #look(x: number, y: number, z: number, speed: number) {
    Object.assign(this.#goal, { x, y, z, speed });
    if (this.#still.matches) {
      Object.assign(this.#camera, { x, y, z });
      return this.#aim();
    }
    this.#aim();
    if (this.#cameraJob && this.#jobs.has(this.#cameraJob)) return;
    this.#cameraJob = this.#run((_t, dt) => {
      const { x: gx, y: gy, z: gz, speed: k } = this.#goal;
      const c = this.#camera;
      const step = 1 - Math.exp(-dt * k);
      c.x += (gx - c.x) * step;
      c.y += (gy - c.y) * step;
      c.z += (gz - c.z) * step;
      this.#aim();
      return Math.abs(gx - c.x) + Math.abs(gy - c.y) > 0.4 || Math.abs(gz - c.z) > 0.002;
    });
  }
}
