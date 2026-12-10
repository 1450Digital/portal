import type { CSSProperties, ReactNode } from "react";

/** The one meaning each signal colour carries. See docs/DESIGN.md. */
export type Tone = "ok" | "warn" | "danger" | "agent" | "brand" | "empty";

const toneVar: Record<Exclude<Tone, "empty">, string> = {
  ok: "var(--ok)",
  warn: "var(--warn)",
  danger: "var(--danger)",
  agent: "var(--agent)",
  brand: "var(--brand)",
};

/** Portal mark: a 5×5 pixel ring in Vision Purple with a white centre pixel. */
export function Logo({ size = 18 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 20 20" aria-label="Portal" role="img">
      <rect x="4" y="0" width="12" height="4" fill="var(--brand)" />
      <rect x="4" y="16" width="12" height="4" fill="var(--brand)" />
      <rect x="0" y="4" width="4" height="12" fill="var(--brand)" />
      <rect x="16" y="4" width="4" height="12" fill="var(--brand)" />
      <rect x="8" y="8" width="4" height="4" fill="var(--text)" />
    </svg>
  );
}

/** Status marker: a square, never a dot. 7px in lists, 14px in the sync map. */
export function StatusSquare({ tone, size = 7 }: { tone: Tone; size?: number }) {
  const style: CSSProperties =
    tone === "empty"
      ? { width: size, height: size, border: "1px solid #444444", flexShrink: 0 }
      : { width: size, height: size, background: toneVar[tone], flexShrink: 0 };
  return <span style={{ display: "inline-block", ...style }} />;
}

/** Solid signal chip with black text (white text on brand). */
export function Chip({ tone, children }: { tone: Tone; children: ReactNode }) {
  const filled = tone !== "empty";
  return (
    <span
      style={{
        display: "inline-flex",
        alignItems: "center",
        padding: "2px 6px",
        borderRadius: "var(--radius-chip)",
        fontFamily: "var(--font-mono)",
        fontSize: 11,
        lineHeight: "14px",
        fontWeight: 500,
        whiteSpace: "nowrap",
        background: filled ? toneVar[tone] : "transparent",
        border: filled ? "none" : "1px solid #333333",
        color: tone === "brand" ? "var(--text)" : filled ? "var(--on-signal)" : "var(--text-4)",
      }}
    >
      {children}
    </span>
  );
}

type ButtonProps = {
  variant?: "primary" | "ghost" | "danger";
  icon?: ReactNode;
  children: ReactNode;
  onClick?: () => void;
  disabled?: boolean;
  type?: "button" | "submit";
};

/**
 * Primary = White Base fill + black text. Purple is never a button colour.
 * Danger (Flame fill, black text) only for the one destructive action in a dialog.
 */
export function Button({ variant = "primary", icon, children, onClick, disabled, type = "button" }: ButtonProps) {
  const fill = variant === "primary" ? "var(--text)" : variant === "danger" ? "var(--danger)" : null;
  return (
    <button
      type={type}
      onClick={onClick}
      disabled={disabled}
      className="p-button"
      style={{
        opacity: disabled ? 0.4 : 1,
        display: "inline-flex",
        alignItems: "center",
        gap: 8,
        padding: "7px 12px",
        borderRadius: "var(--radius-control)",
        border: fill ? `1px solid ${fill}` : "1px solid var(--control-border)",
        background: fill ?? "transparent",
        color: fill ? "#000000" : "var(--text)",
        font: "500 13px/18px var(--font-ui)",
        whiteSpace: "nowrap",
        cursor: disabled ? "default" : "pointer",
      }}
    >
      {icon}
      {children}
    </button>
  );
}

/** Numbered section header: [01] Title  secondary */
export function SectionHeader({
  index,
  tone,
  title,
  hint,
  right,
}: {
  index: string;
  tone: Tone;
  title: string;
  hint?: string;
  right?: ReactNode;
}) {
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 10, paddingBottom: 14 }}>
      <Chip tone={tone}>{index}</Chip>
      <span style={{ fontWeight: 600, whiteSpace: "nowrap" }}>{title}</span>
      {hint && <span className="p-secondary">{hint}</span>}
      <span style={{ flex: 1 }} />
      {right}
    </div>
  );
}

const mosaicPalettes = {
  brand: ["#A000FF", "#8F00E6", "#7A00C4", "#5C0094", "#3D0063", "#22003A", null],
  agent: ["#7EE8FC", "#5CCFE6", "#3FA8C0", "#2A7F93", "#1A5664", "#0F3039", null],
} as const;

/** Deterministic PRNG so a mosaic looks the same on every render. */
function mulberry32(seed: number) {
  return () => {
    seed |= 0;
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/**
 * Pixel mosaic panel. Only for the three key moments in DESIGN.md:
 * pairing words (brand), `portal run` (agent), onboarding brand pane (brand).
 */
export function Mosaic({
  width,
  height,
  cell,
  palette,
  seed = 7,
  fade = 0.6,
}: {
  width: number;
  height: number;
  cell: number;
  palette: keyof typeof mosaicPalettes;
  seed?: number;
  fade?: number;
}) {
  const colors = mosaicPalettes[palette];
  const rand = mulberry32(seed);
  const rects: ReactNode[] = [];
  for (let y = 0; y < height; y += cell) {
    for (let x = 0; x < width; x += cell) {
      const i = Math.min(colors.length - 1, Math.floor((rand() + (x / width) * fade) * colors.length));
      const fill = colors[i];
      if (fill) rects.push(<rect key={`${x}-${y}`} x={x} y={y} width={cell} height={cell} fill={fill} />);
    }
  }
  return (
    <svg width={width} height={height} viewBox={`0 0 ${width} ${height}`} aria-hidden="true" style={{ display: "block" }}>
      {rects}
    </svg>
  );
}
