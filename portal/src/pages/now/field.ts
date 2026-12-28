import type { Move, Stand } from "./scene.ts";

// field.ts moves the planes and the vehicles over the stands of the page Now. React draws
// the stands (Apron.tsx); each thing that drives is a copy of a drawing in the page. An
// animation shows only what happened, and no button waits for it. When the person wants less
// motion, or the page is in the background, each thing goes to its place at once.

type Point = [x: number, y: number];
type Job = (seconds: number) => boolean;
type Ease = (k: number) => number;

const lessMotion = window.matchMedia("(prefers-reduced-motion: reduce)");
export const still = () => lessMotion.matches || document.hidden;

const slow: Ease = (k) => 1 - (1 - k) ** 2.4;
const both: Ease = (k) => (k < 0.5 ? 2 * k * k : 1 - (2 - 2 * k) ** 2 / 2);
const fast: Ease = (k) => k * k;
const wait = (ms: number) => new Promise<void>((done) => window.setTimeout(done, still() ? 0 : ms));

// One clock for all that drives. It stops when nothing moves.
const jobs = new Set<Job>();
let frame = 0;
let before = 0;
function tick(now: number) {
  const seconds = Math.min(0.05, (now - before) / 1000);
  before = now;
  for (const job of [...jobs]) if (job(seconds)) jobs.delete(job);
  frame = jobs.size ? requestAnimationFrame(tick) : 0;
}
function go(job: Job) {
  jobs.add(job);
  if (frame) return;
  before = performance.now();
  frame = requestAnimationFrame(tick);
}

/** wayOf makes a path with round corners through the points. */
function wayOf(points: Point[], radius: number): SVGPathElement {
  let d = `M${points[0]}`;
  for (let i = 1; i < points.length - 1; i++) {
    const [a, b, c] = [points[i - 1], points[i], points[i + 1]];
    const la = Math.hypot(b[0] - a[0], b[1] - a[1]) || 1;
    const lc = Math.hypot(c[0] - b[0], c[1] - b[1]) || 1;
    const ra = Math.min(radius, la / 2) / la;
    const rc = Math.min(radius, lc / 2) / lc;
    d += `L${b[0] - (b[0] - a[0]) * ra} ${b[1] - (b[1] - a[1]) * ra}`;
    d += `Q${b} ${b[0] + (c[0] - b[0]) * rc} ${b[1] + (c[1] - b[1]) * rc}`;
  }
  const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  path.setAttribute("d", `${d}L${points.at(-1)}`);
  return path;
}

interface Drive {
  ms: number;
  /** The turn of the thing against its way: 180 goes backwards. */
  turn?: number;
  ease?: Ease;
  radius?: number;
  /** The direction at the end. */
  end?: number;
}

/** Mover is one thing that can drive. Its place is the middle of its drawing. */
class Mover {
  el: HTMLElement;
  x = 0;
  y = 0;
  angle = 0;
  scale: number;
  /** The taxiway of its stand. */
  lane = 0;
  /** It drives to its stand now. */
  comes = false;
  #drive: symbol | null = null;

  constructor(box: Element, drawing: Element, kind: string, scale: number) {
    this.el = document.createElement("div");
    this.el.className = `mover ${kind}`;
    this.el.append(drawing.cloneNode(true));
    this.scale = scale;
    box.append(this.el);
  }
  put(x: number, y: number, angle = 0) {
    Object.assign(this, { x, y, angle });
    this.el.style.transform = `translate(${x}px,${y}px) rotate(${angle}deg) scale(${this.scale}) translate(-50%,-50%)`;
    return this;
  }
  stop() {
    this.#drive = null;
    this.comes = false;
  }
  /** drive ends with false when a new move stops it, or when the thing is gone. */
  drive(points: Point[], { ms, turn = 0, ease = slow, radius = 22, end }: Drive): Promise<boolean> {
    const me = Symbol();
    this.#drive = me;
    const last = points[points.length - 1];
    return new Promise((done) => {
      if (still() || !this.el.isConnected) {
        this.put(...last, end ?? this.angle);
        return done(true);
      }
      const way = wayOf(points, radius);
      const long = way.getTotalLength();
      let k = 0;
      go((seconds) => {
        if (this.#drive !== me || !this.el.isConnected) {
          done(false);
          return true;
        }
        k = Math.min(1, k + (seconds * 1000) / ms);
        const at = ease(k) * long;
        const p = way.getPointAtLength(Math.max(0, at - 1));
        const q = way.getPointAtLength(Math.min(long, at + 1));
        this.put(q.x, q.y, (Math.atan2(q.y - p.y, q.x - p.x) * 180) / Math.PI + 90 + turn);
        if (k < 1) return false;
        this.put(...last, end ?? this.angle);
        done(true);
        return true;
      });
    });
  }
  /** glide goes to a near place with no way: the stands moved. */
  glide(x: number, y: number, scale: number) {
    const me = Symbol();
    this.#drive = me;
    const from = { x: this.x, y: this.y, angle: this.angle, scale: this.scale };
    if (still() || Math.hypot(x - from.x, y - from.y) < 1) {
      this.scale = scale;
      this.put(x, y);
      return;
    }
    let t = 0;
    go((seconds) => {
      if (this.#drive !== me || !this.el.isConnected) return true;
      t = Math.min(1, t + seconds / 0.52);
      const k = slow(t);
      this.scale = from.scale + (scale - from.scale) * k;
      this.put(from.x + (x - from.x) * k, from.y + (y - from.y) * k, from.angle * (1 - k));
      return t === 1;
    });
  }
  async leave(ms = 250) {
    if (!still()) await this.el.animate({ opacity: 0 }, { duration: ms, fill: "forwards" }).finished.catch(() => {});
    this.#drive = null;
    this.el.remove();
  }
}

interface Place {
  x: number;
  y: number;
  scale: number;
  /** The middle of the taxiway of the stand. */
  lane: number;
  /** The way between this stand and the one before. */
  gap: number;
  /** The width of the painted box. */
  wide: number;
}

export class Field {
  #el: HTMLElement;
  #movers: HTMLElement;
  #planes = new Map<string, Mover>();
  #vans = new Set<string>();
  #first = true;
  #size: ResizeObserver;

  constructor(el: HTMLElement) {
    this.#el = el;
    this.#movers = this.#find(".movers") as HTMLElement;
    this.#size = new ResizeObserver(() => this.#park());
    this.#size.observe(el);
  }
  close() {
    this.#size.disconnect();
    for (const e of this.#el.querySelectorAll(".mover")) if (e.parentElement === this.#movers) e.remove();
    this.#planes.clear();
  }

  /** show puts a plane on each stand. A new plane comes over the taxiway, and one with no stand leaves. */
  show(stands: Stand[]) {
    const news = stands.filter((x) => !this.#planes.has(x.id));
    const drives = !this.#first && !still() && news.length < 4;
    for (const [id, plane] of this.#planes)
      if (!stands.some((x) => x.id === id)) {
        this.#planes.delete(id);
        void this.#leaves(plane);
      }
    for (const s of stands) {
      const at = this.#at(s.id);
      if (!at) continue;
      let plane = this.#planes.get(s.id);
      if (!plane) {
        plane = new Mover(this.#movers, this.#drawing("plane"), "plane", at.scale);
        plane.el.dataset.program = s.program;
        this.#planes.set(s.id, plane);
        if (drives) void this.#comes(s.id, plane, at);
        else plane.put(at.x, at.y);
      } else if (!plane.comes && Math.hypot(plane.x - at.x, plane.y - at.y) > 1) plane.glide(at.x, at.y, at.scale);
      plane.lane = at.lane;
      plane.el.classList.toggle("works", s.state === "works");
      plane.el.classList.toggle("waits", s.state === "limit");
    }
    this.#first = false;
  }
  /** play shows what happened since the last state. */
  play(moves: Move[]) {
    if (still() || this.#phone()) return;
    for (const m of moves.slice(0, 6)) {
      if (m.kind === "call" && m.service) void this.#van(m.service, m.id);
      if (m.kind === "job") void this.#carts(m.id);
      if (m.kind === "resume") void this.#fuel(m.id);
    }
  }
  /** plane gives the drawing of the plane on a stand. */
  plane = (id: string) => this.#planes.get(id)?.el.firstElementChild;

  // ---- Where things are ----

  #find = (of: string) => this.#el.querySelector<HTMLElement>(of);
  #drawing = (name: string) => this.#find(`[data-drawing="${name}"] svg`) as Element;
  #phone = () => getComputedStyle(this.#find(".road") as HTMLElement).display === "none";
  #at(id: string): Place | null {
    const stand = this.#find(`[data-stand="${CSS.escape(id)}"]`);
    const pad = stand?.querySelector(".pad")?.getBoundingClientRect();
    if (!stand || !pad) return null;
    const o = this.#el.getBoundingClientRect();
    const r = stand.getBoundingClientRect();
    const phone = this.#phone();
    const lane = Number.parseFloat(getComputedStyle(stand).getPropertyValue("--lane")) || 46;
    return {
      x: pad.left - o.left + pad.width / 2,
      y: pad.top - o.top + pad.height / 2 + (phone ? 0 : 4),
      scale: Math.min((pad.height - (phone ? 10 : 16)) / 196, (pad.width - (phone ? 8 : 30)) / 186),
      lane: r.bottom - o.top - lane / 2,
      gap: Math.max(14, r.left - o.left - 15), // the first stand is at the edge of the picture
      wide: pad.width,
    };
  }
  /** #park puts each plane on its stand at once: the window has a new size. */
  #park() {
    for (const [id, plane] of this.#planes) {
      const at = this.#at(id);
      if (!at) continue;
      plane.stop();
      plane.scale = at.scale;
      plane.lane = at.lane;
      plane.put(at.x, at.y);
    }
  }
  #middle(e: Element): Point & { bottom: number } {
    const o = this.#el.getBoundingClientRect();
    const r = e.getBoundingClientRect();
    return Object.assign([r.left - o.left + r.width / 2, r.top - o.top + r.height / 2] as Point, {
      bottom: r.bottom - o.top,
    });
  }

  // ---- What drives ----

  async #comes(id: string, plane: Mover, at: Place) {
    plane.comes = true;
    if (this.#phone()) {
      plane.put(-60, at.y, 90);
      await plane.drive(
        [
          [-60, at.y],
          [at.x, at.y],
        ],
        { ms: 900, end: 0 },
      );
    } else {
      plane.put(-90, at.lane, 90);
      await plane.drive(
        [
          [-90, at.lane],
          [at.x, at.lane],
          [at.x, at.y],
        ],
        { ms: 2300, radius: 44, end: 0 },
      );
    }
    plane.comes = false;
    const now = this.#planes.get(id) === plane && this.#at(id); // the stands can move while it comes
    if (now) plane.glide(now.x, now.y, now.scale);
  }
  async #leaves(plane: Mover) {
    plane.el.classList.remove("works");
    const { x, y, lane } = plane;
    if (still() || this.#phone()) return void plane.leave();
    const wide = this.#el.getBoundingClientRect().width;
    if (
      await plane.drive(
        [
          [x, y],
          [x, lane],
          [x - 70, lane],
        ],
        { ms: 1500, turn: 180, ease: both, radius: 40 },
      )
    )
      await plane.drive(
        [
          [x - 70, lane],
          [wide + 130, lane],
        ],
        { ms: 1700, ease: fast },
      );
    await plane.leave(0);
  }
  async #van(service: string, id: string) {
    const at = this.#at(id);
    const bay = this.#find(`[data-bay="${CSS.escape(service)}"]`);
    const parked = bay?.querySelector<HTMLElement>(".parked");
    if (!at || !bay || !parked || this.#vans.has(service)) return;
    this.#vans.add(service);
    const [x, y] = this.#middle(parked);
    const road = this.#middle(this.#find(".road") as HTMLElement)[1];
    const side = at.x - Math.min(at.wide / 2 - 18, at.scale * 90);
    const near = at.y + at.scale * 62;
    const way: Point[] = [
      [x, y],
      [x, road],
      [at.gap, road],
      [at.gap, near],
      [side, near],
    ];
    const van = new Mover(this.#movers, parked.firstElementChild as Element, "vehicle", 0.8).put(x, y, 180);
    parked.style.opacity = "0";
    if (await van.drive(way, { ms: 1700, ease: both, radius: 16 })) {
      await wait(1500);
      await van.drive(way.toReversed(), { ms: 1500, ease: both, radius: 16 });
    }
    await van.leave(0);
    parked.style.opacity = "";
    this.#vans.delete(service);
  }
  async #carts(id: string) {
    const at = this.#at(id);
    const door = this.#find(".door");
    if (!at || !door) return;
    const [x] = this.#middle(door);
    const out: Point = [at.x + at.scale * 40, at.y + at.scale * 70];
    const carts = new Mover(this.#movers, this.#drawing("carts"), "vehicle", 1).put(...out);
    const way: Point[] = [out, [out[0], at.lane], [x, at.lane], [x, this.#middle(door).bottom - 4]];
    await carts.drive(way, { ms: 2300, ease: both });
    await carts.leave();
  }
  async #fuel(id: string) {
    const at = this.#at(id);
    if (!at) return;
    const from = this.#el.getBoundingClientRect().width + 60;
    const x = at.x + Math.min(at.wide / 2 - 16, at.scale * 92);
    const y = at.y + at.scale * 50;
    const truck = new Mover(this.#movers, this.#drawing("fuel"), "vehicle", 1.1).put(from, at.lane);
    if (
      await truck.drive(
        [
          [from, at.lane],
          [x, at.lane],
          [x, y],
        ],
        { ms: 1700, radius: 26 },
      )
    ) {
      await wait(900);
      await truck.drive(
        [
          [x, y],
          [x, at.lane],
          [from, at.lane],
        ],
        { ms: 1400, ease: both, radius: 26 },
      );
    }
    await truck.leave(0);
  }
}
