/**
 * A relay's address as someone types it: https unless they say otherwise,
 * and without a path. Null if it isn't one, or is plain http to another
 * machine (the CLI refuses that too).
 */
export function relayURL(typed: string): string | null {
  const s = typed.trim();
  if (!s || /\s/.test(s)) return null;
  let u: URL;
  try {
    u = new URL(/^[a-z][a-z0-9+.-]*:\/\//i.test(s) ? s : `https://${s}`);
  } catch {
    return null;
  }
  const local = u.hostname === "localhost" || u.hostname === "127.0.0.1" || u.hostname === "[::1]";
  if (u.protocol !== "https:" && !(u.protocol === "http:" && local)) return null;
  if (u.username || u.password || (!local && !u.hostname.includes("."))) return null;
  return u.origin;
}
