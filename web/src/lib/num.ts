/** An integer step marks settings that Go decodes as integers. */
export function parseNum(text: string, min: number, max?: number, step = 1): number | null {
  if (!text.trim()) return null;
  const n = Number(text);
  if (!Number.isFinite(n) || (Number.isInteger(step) && !Number.isInteger(n))) return null;
  return Math.min(max ?? Infinity, Math.max(min, n));
}
