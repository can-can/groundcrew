import { memo, type ReactNode, useEffect, useRef } from "react";
import { createStore } from "../lib/store.ts";
import { Carts, FuelTruck, Plane, PlaneShadow, Tower as TowerDrawing, Van } from "../ui/planes.tsx";
import { Apron, bays, centre, lampPlaces, type Scene, taxiway } from "./apron.ts";

// The picture of the onboarding: an airport apron from above. The tower is the broker, a
// plane is an agent, its stand is the sandbox, a van is a service, the hangar is the Mac.
// This file draws it one time; apron.ts moves it. A part that moves has a name (data-part).

/** The scene that the present screen wants. The screen sets it, and the picture goes there. */
export const scene = createStore<Scene | null>(null);

const [x0, y0] = centre;
const range = (from: number, to: number, by: number) =>
  Array.from({ length: Math.ceil((to - from) / by) }, (_, i) => from + i * by);

const joints = [
  ...range(160, 1900, 90).map((x) => `M${x} 250V960`),
  ...range(340, 960, 90).map((y) => `M100 ${y}H1900`),
  ...range(-1600, 4600, 140).map((x) => `M${x} 960V1120`),
].join("");
const mown = range(-3200, 5200, 230)
  .map((x) => `M${x} 2400L${x + 1000} -1400H${x + 1115}L${x + 115} 2400Z`)
  .join("");
const cover = { x: -3400, y: -1500, width: 8800, height: 4100 };

const Tug = (
  <>
    <rect x="-11" y="-17" width="22" height="34" rx="4" className="hi" />
    <rect x="-8" y="-6" width="16" height="12" rx="2" className="glass" />
    <rect x="-2" y="17" width="4" height="12" className="dark" />
  </>
);
const ServiceVan = (
  <Van
    roof={<rect x="-10" y="-12" width="20" height="38" rx="3" data-of="roof" />}
    letter={<text y="12.5" textAnchor="middle" className="letter" data-of="letter" />}
  />
);
const Belt = (
  <>
    <rect x="-9" y="-26" width="18" height="52" rx="3" className="hi" />
    <rect x="-5" y="-23" width="10" height="46" className="dark" />
    <path d="M-5 -14H5M-5 -4H5M-5 6H5M-5 16H5" className="rib" />
  </>
);
const Vehicle = ({ part, children }: { part: string; children: ReactNode }) => (
  <g data-part={part}>
    <rect x="-19" y="-52" width="46" height="112" rx="9" className="cast" />
    <g transform="scale(2)">{children}</g>
    <circle r="6" className="beacon" />
  </g>
);

const Stand = ({ x, n }: { x: number; n: number }) => (
  <g data-part={`stand${n}`}>
    <path d={`M${x} ${taxiway - 120}V372`} className="lead" />
    <path d={`M${x - 28} 392H${x + 28}`} className="lead" />
    <rect x={x - 225} y="330" width="450" height="540" rx="10" className="wall" />
    <g transform={`translate(${x - 225} 262)`}>
      <rect width="50" height="50" rx="6" className="plate" />
      <text x="25" y="37" textAnchor="middle" className="number">
        {n}
      </text>
    </g>
  </g>
);
/** Line is a pipe from the tower. Its lights go to the plane; they go both ways when an agent can also write. */
const Line = ({ part, d }: { part: string; d: string }) => (
  <g className="line" data-part={part}>
    <path className="pipe" d={d} />
    <path className="flow there" d={d} />
    <path className="flow back" d={d} />
  </g>
);

const Ground = () => (
  <>
    <path className="grass" d="M-3400 -1500H5400V2600H-3400Z" />
    <path className="mown" d={mown} />
    <path className="concrete" d="M100 250H1900V964H100ZM1660 160H1890V252H1660Z" />
    <path className="tarmac" d="M-3400 960H5400V1120H-3400Z" />
    <path className="joint" d={joints} />
    <path className="lead" d={`M-3400 ${taxiway}H5400`} />
    <path className="edge" d="M-3400 1108H5400M-3400 972H100M1900 972H5400" />
    {[430, x0, 1570].map((x, i) => (
      <g key={x}>
        <path className="lead" d={`M${x - 130} ${taxiway}Q${x} ${taxiway} ${x} ${taxiway - 120}`} />
        <Stand x={x} n={i + 1} />
      </g>
    ))}
  </>
);
const Tower = () => (
  <g transform="translate(330 60)">
    <g transform="scale(2.1)">
      <TowerDrawing />
    </g>
    <text x="122" y="-4" className="sign">
      broker
    </text>
    <text x="122" y="26" className="sign small">
      The tower
    </text>
  </g>
);
const Hangar = () => (
  <g transform="translate(1600 -190)">
    <path d="M26 30H376V400H26Z" className="cast" />
    <path d="M0 0H350V370H0Z" className="hangar" />
    <path d="M40 0V370M80 0V370M120 0V370M230 0V370M270 0V370M310 0V370" className="ribs" />
    <path d="M175 0V370" className="ridge" />
    <path d="M36 356H314V378H36Z" className="door" data-part="door" />
    <text x="0" y="-44" className="sign">
      Mac
    </text>
    <text x="0" y="-14" className="sign small">
      The hangar: tests of Apple apps
    </text>
  </g>
);
const Yard = () => (
  <>
    <path className="concrete" d="M640 -40H1232V160H640Z" />
    <path className="tarmac" d="M640 156H1662V222H640Z" />
    {bays.map((x) => (
      <rect key={x} x={x - 48} y="-26" width="96" height="172" rx="7" className="bay" />
    ))}
    <text x="652" y="-126" className="sign">
      Connectors
    </text>
    <text x="652" y="-94" className="sign small">
      One van is one service
    </text>
    <Line part="trunk" d="M330 166V237H1630M490 237V326M1060 237V326M1630 237V326" />
    {bays.map((x, i) => (
      <Line key={x} part={`line${i}`} d={`M${x} -34V-64H478L416 4`} />
    ))}
  </>
);
const hose = "M1122 486C1096 520 1132 566 1096 606";

const Lights = () => (
  <>
    <rect {...cover} fill="#07131f" data-part="night" />
    <rect {...cover} fill="url(#apron-pool)" data-part="dusk" />
    <rect {...cover} fill="url(#apron-sunrise)" data-part="dawn" />
    <g className="lamp blue" data-part="taxi">
      {range(-1560, 4600, 95).map((x) => (
        <circle key={x} cx={x} cy="1132" r="6" />
      ))}
    </g>
    {lampPlaces.map(([x, y], i) => (
      <g className="lamp" data-part={`lamp${i}`} key={`${x}-${y}`}>
        <circle cx={x} cy={y} r="120" fill="url(#apron-glow)" />
        <circle cx={x} cy={y} r="9" className="bulb" />
      </g>
    ))}
  </>
);

/** World is the picture. It does not draw again: apron.ts owns what moves in it. */
export const World = memo(function World() {
  const box = useRef<SVGSVGElement>(null);
  useEffect(() => {
    if (!box.current) return;
    const apron = new Apron(box.current);
    const show = () => {
      const now = scene.get();
      if (now) apron.show(now);
    };
    show();
    const stop = scene.subscribe(show);
    return () => {
      stop();
      apron.close();
      scene.set(null);
    };
  }, []);
  return (
    // The screens tell the same in words.
    <svg ref={box} className="world" aria-hidden="true">
      <defs>
        <radialGradient id="apron-pool" gradientUnits="userSpaceOnUse" cx={x0} cy={y0} r="760">
          <stop offset="0" stopColor="#07131f" stopOpacity=".02" />
          <stop offset=".45" stopColor="#07131f" stopOpacity=".2" />
          <stop offset="1" stopColor="#07131f" stopOpacity=".86" />
        </radialGradient>
        <radialGradient id="apron-glow">
          <stop offset="0" stopColor="#fff6cf" />
          <stop offset=".22" stopColor="#ffe08a" stopOpacity=".55" />
          <stop offset="1" stopColor="#ffd35c" stopOpacity="0" />
        </radialGradient>
        <linearGradient id="apron-sunrise" gradientUnits="userSpaceOnUse" x1="2200" y1="-200" x2="-200" y2="1500">
          <stop offset="0" stopColor="#ffb257" stopOpacity=".42" />
          <stop offset=".6" stopColor="#ffd9a0" stopOpacity=".08" />
          <stop offset="1" stopColor="#ffd9a0" stopOpacity="0" />
        </linearGradient>
      </defs>
      <g data-part="camera">
        <Ground />
        <Tower />
        <Hangar />
        <Yard />
        <g data-part="hose">
          <path className="hose" d={hose} pathLength="100" />
          <path className="flow" d={hose} />
        </g>
        <g data-part="shadow">
          <PlaneShadow />
        </g>
        <g data-part="plane">
          <Plane />
        </g>
        <g data-part="cargo">
          <Vehicle part="belt">{Belt}</Vehicle>
          <Vehicle part="carts">
            <Carts />
          </Vehicle>
          {["#2f6fb0", "#a4432c", "#e6b012"].map((colour) => (
            <rect key={colour} className="box" x="936" y="687" width="24" height="20" rx="3" fill={colour} />
          ))}
        </g>
        <Vehicle part="fuel">
          <FuelTruck />
        </Vehicle>
        <Vehicle part="tug">{Tug}</Vehicle>
        {bays.map((x, i) => (
          <Vehicle key={x} part={`van${i}`}>
            {ServiceVan}
          </Vehicle>
        ))}
        <g data-part="guide">
          <ellipse cx="8" cy="10" rx="24" ry="15" className="cast" />
          <g data-part="wands">
            <path d="M-18 6-34 36M18 6 34 36" className="wand" />
          </g>
          <ellipse rx="22" ry="13" className="hi" />
          <circle r="9" fill="#f7d9b8" />
        </g>
        <Lights />
      </g>
    </svg>
  );
});
