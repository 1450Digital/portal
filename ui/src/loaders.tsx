import { type CSSProperties, type ReactNode, useEffect, useRef, useState } from "react";
import { mosaicPalettes, mulberry32 } from "./mosaic";

/*
 * Loading states (docs/DESIGN.md, "Loading"). One idea: a mosaic resolving.
 * Pixels change shade one tick at a time, in a scattered order; nothing
 * spins, slides smoothly, glows or fades.
 *
 *   Pixels / Working / Busy   an action is running: rows, buttons, links
 *   PortalLoader              the window, or a whole screen, isn't there yet
 *   Skeleton / Bone           data on its way, in the shape it will have
 *   Progress                  a long job, with a known share done or not
 *   Waiting                   nothing to do until someone else acts
 */

/**
 * When to show a loader. `on`: render it instead of the content; `shown`:
 * it may be visible. A response within `delay` ms shows no loader at all,
 * and one that did appear stays at least `min` ms, so nothing flashes.
 */
export function usePending(active: boolean, { delay = 160, min = 480 }: { delay?: number; min?: number } = {}): { on: boolean; shown: boolean } {
  const [shown, setShown] = useState(false);
  const since = useRef(0);
  useEffect(() => {
    if (active === shown) return;
    const wait = active ? delay : Math.max(0, min - (performance.now() - since.current));
    const t = setTimeout(() => {
      since.current = performance.now();
      setShown(active);
    }, wait);
    return () => clearTimeout(t);
  }, [active, shown, delay, min]);
  return { on: active || shown, shown };
}

// ---- Film: pixel frames side by side, moved one frame per tick ----

/** A cell's shade: a colour, or a share of the text colour around it. */
type Shade = string | number | null;

interface Strip {
  cols: number;
  rows: number;
  /** Frames that play; one more follows them, for reduced motion. */
  count: number;
  paths: { d: string; shade: string | number }[];
}

function strip(cols: number, frames: Shade[][], still: Shade[]): Strip {
  const d = new Map<string | number, string>();
  [...frames, still].forEach((cells, f) =>
    cells.forEach((shade, i) => {
      if (shade === null) return;
      d.set(shade, `${d.get(shade) ?? ""}M${f * cols + (i % cols)} ${Math.floor(i / cols)}h1v1h-1z`);
    }),
  );
  return { cols, rows: still.length / cols, count: frames.length, paths: [...d].map(([shade, path]) => ({ shade, d: path })) };
}

/** Plays a strip with one stepped transform on one layer. Decorative. */
function Film({ strip: s, cell, tick }: { strip: Strip; cell: number; tick: number }) {
  const width = s.cols * cell;
  const style = { "--px-end": `${-s.count * width}px`, animationDuration: `${s.count * tick}ms`, animationTimingFunction: `steps(${s.count})` } as CSSProperties;
  return (
    <span className="px-film" style={{ width, height: s.rows * cell }} aria-hidden="true">
      <svg width={width * (s.count + 1)} height={s.rows * cell} viewBox={`0 0 ${s.cols * (s.count + 1)} ${s.rows}`} shapeRendering="crispEdges" style={style}>
        {s.paths.map(({ d, shade }) => (
          <path key={shade} d={d} {...(typeof shade === "number" ? { fill: "currentColor", opacity: shade } : { fill: shade })} />
        ))}
      </svg>
    </span>
  );
}

// ---- An action is running ----

const pixelsStrip = (() => {
  // The tick each of the 3×3 pixels lights up at: scattered, never a circle.
  const at = [0, 5, 2, 7, 4, 8, 3, 1, 6];
  const shades = [1, 0.6, 0.35];
  const frames = at.map((_, t) => at.map((a) => shades[(t - a + 9) % 9] ?? 0.16));
  return strip(3, frames, [0.16, 0.16, 0.16, 1, 1, 1, 0.16, 0.16, 0.16]); // still: an ellipsis
})();

/** A 12px mosaic in the text colour around it. Decorative: pair it with words. */
export function Pixels() {
  return <Film strip={pixelsStrip} cell={4} tick={100} />;
}

/** Pixels with a mono label, for a row or a line of its own. */
export function Working({ label }: { label: string }) {
  return (
    <span className="px-line" role="status">
      <Pixels />
      <span className="p-label">{label}</span>
    </span>
  );
}

/**
 * Puts the pixels over what a button, link or segment says, in exactly its
 * width. The label shows beside them only if it fits; it is always read out.
 * Pass `shown` only if usePending already ran for this action.
 */
export function Busy({ on, shown, label, children }: { on: boolean; shown?: boolean; label?: string; children: ReactNode }) {
  const own = usePending(on);
  const visible = shown ?? own.shown;
  return (
    <span className="px-busy">
      <span className={visible ? "px-gone" : undefined}>{children}</span>
      {visible && (
        <span className="px-busy-work" role="status">
          <span className="px-busy-pixels">
            <Pixels />
          </span>
          {label && <span>{label}</span>}
        </span>
      )}
    </span>
  );
}

// ---- The window, or a whole screen ----

const portalStrip = (() => {
  const [full, , bright, mid, dim, off] = mosaicPalettes.brand;
  const ramp = [off, dim, mid, bright, full] as string[];
  // The logo's ring on its 5×5 grid, clockwise, and the order it resolves in.
  const ring = [1, 2, 3, 9, 14, 19, 23, 22, 21, 15, 10, 5];
  const order = [0, 7, 3, 10, 5, 1, 8, 11, 4, 6, 2, 9];
  const CENTRE = 12;
  const rise = 6 + ramp.length - 2; // two pixels start per tick; the last has its full shade here
  const hold = 6;
  const frame = (t: number): Shade[] => {
    const cells: Shade[] = Array(25).fill(null);
    order.forEach((r, k) => {
      const start = Math.floor(k / 2);
      const up = t - start;
      const down = t - (rise + hold) - start;
      const level = Math.min(ramp.length - 1, Math.max(0, up)) - Math.min(ramp.length - 1, Math.max(0, down));
      cells[ring[r]] = ramp[level];
    });
    cells[CENTRE] = "#F8F8F8";
    return cells;
  };
  const count = 2 * rise + hold + 1;
  return strip(5, Array.from({ length: count }, (_, t) => frame(t)), frame(5));
})();

/**
 * The logo resolving out of its mosaic: Portal itself isn't ready yet. Sizes
 * in multiples of 5. One per window, and the only loader in purple.
 */
export function PortalLoader({ size = 40, label, center }: { size?: number; label?: string; center?: boolean }) {
  return (
    <div className={center ? "px-portal px-portal-center" : "px-portal"} role="status">
      <Film strip={portalStrip} cell={size / 5} tick={80} />
      {label && <span className="p-label">{label}</span>}
    </div>
  );
}

// ---- Data on its way ----

const GREYS = ["#151515", "#1C1C1C", "#252525", "#303030"];

/** A mosaic of greys, as one path per shade. */
function greyMosaic(cols: number, rows: number, seed: number) {
  const rand = mulberry32(seed);
  const d = GREYS.map(() => "");
  for (let y = 0; y < rows; y++) for (let x = 0; x < cols; x++) d[Math.floor(rand() * GREYS.length)] += `M${x} ${y}h1v1h-1z`;
  return d;
}

/**
 * One piece of missing data: `w` px wide (whole cells), centred in the line
 * height of the text it stands for. `at` is its place in the wave.
 */
export function Bone({ w, line = 18, cell = 4, rows = 2, at = 0 }: { w: number; line?: number; cell?: number; rows?: number; at?: number }) {
  const cols = Math.max(1, Math.round(w / cell));
  const seed = cols * 31 + at * 7 + rows;
  const layer = (s: number, className?: string) => (
    <svg
      className={className}
      width={cols * cell}
      height={rows * cell}
      viewBox={`0 0 ${cols} ${rows}`}
      shapeRendering="crispEdges"
      style={className ? { animationDelay: `${(at % 12) * 100 - 1200}ms` } : undefined}
    >
      {greyMosaic(cols, rows, s).map((d, i) => (
        <path key={i} d={d} fill={GREYS[i]} />
      ))}
    </svg>
  );
  return (
    <span className="px-bone" style={{ height: line }} aria-hidden="true">
      <span style={{ width: cols * cell, height: rows * cell }}>
        {layer(seed)}
        {layer(seed + 97, "px-bone-turn")}
      </span>
    </span>
  );
}

/**
 * Wraps the bones of a table or a screen. Give it the real layout, headings
 * and labels, with bones only where the data goes, so nothing moves when it
 * arrives. Never over data already on screen.
 */
export function Skeleton({ label, shown = true, className, children }: { label: string; shown?: boolean; className?: string; children: ReactNode }) {
  return (
    <div className={className} style={shown ? undefined : { visibility: "hidden" }} role="status" aria-busy="true">
      <span className="p-sr">{label}</span>
      {children}
    </div>
  );
}

// ---- A long job ----

const progressShades = {
  text: ["#F8F8F8", "#C9C9C9", "#969696", "#636363", "#3A3A3A", "#242424", null],
  brand: mosaicPalettes.brand,
} as const;

type ProgressTone = keyof typeof progressShades;

const EDGE = 12; // cells the front edge takes to thin out

/** Cells that thin out to the right (or the left), like the Mosaic panel. */
function edge(tone: ProgressTone, rows: number, flip = false) {
  const shades = progressShades[tone];
  const rand = mulberry32(flip ? 5 : 3);
  const rects: ReactNode[] = [];
  for (let y = 0; y < rows; y++) {
    for (let x = 0; x < EDGE; x++) {
      const fill = shades[Math.min(shades.length - 1, Math.floor((rand() * 0.45 + (x / EDGE) * 0.75) * shades.length))];
      if (fill) rects.push(<rect key={`${x}-${y}`} x={flip ? EDGE - 1 - x : x} y={y} width="1" height="1" fill={fill} />);
    }
  }
  return (
    <svg width={EDGE * 4} height={rows * 4} viewBox={`0 0 ${EDGE} ${rows}`} shapeRendering="crispEdges">
      {rects}
    </svg>
  );
}

/**
 * A bar of 4px cells, as wide as its container. With `value` (0 to 1) it
 * fills behind a mosaic edge; without, a piece of mosaic crosses it. White,
 * or purple when Portal itself is what's changing (an app update).
 */
export function Progress({ value, label, tone = "text", rows = 2 }: { value?: number; label: string; tone?: ProgressTone; rows?: 1 | 2 }) {
  const v = value === undefined ? undefined : Math.min(1, Math.max(0, Number.isFinite(value) ? value : 0));
  return (
    <div
      className="px-progress"
      style={{ height: rows * 4, "--px-fill": progressShades[tone][0] } as CSSProperties}
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={v === undefined ? undefined : Math.round(v * 100)}
    >
      {v === undefined ? (
        <span className="px-progress-sweep">
          {edge(tone, rows, true)}
          <span />
          {edge(tone, rows)}
        </span>
      ) : (
        <span className="px-progress-fill" style={{ "--px-v": v } as CSSProperties}>
          <span />
          {edge(tone, rows)}
        </span>
      )}
    </div>
  );
}

// ---- Someone else's turn ----

/**
 * Waiting for a person or another machine: an empty square whose one pixel
 * blinks slowly, like a cursor. Portal isn't working, so it isn't a loader.
 */
export function Waiting({ label }: { label?: ReactNode }) {
  const mark = (
    <span className="px-waiting" aria-hidden="true">
      <span />
    </span>
  );
  if (!label) return mark;
  return (
    <span className="px-line" role="status">
      {mark}
      <span className="p-label">{label}</span>
    </span>
  );
}
