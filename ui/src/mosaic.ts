/** Shades a mosaic is made of, brightest first; null leaves the cell out. */
export const mosaicPalettes = {
  brand: ["#A000FF", "#8F00E6", "#7A00C4", "#5C0094", "#3D0063", "#22003A", null],
  agent: ["#7EE8FC", "#5CCFE6", "#3FA8C0", "#2A7F93", "#1A5664", "#0F3039", null],
} as const;

/** Deterministic PRNG so a mosaic looks the same on every render. */
export function mulberry32(seed: number) {
  return () => {
    seed |= 0;
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}
