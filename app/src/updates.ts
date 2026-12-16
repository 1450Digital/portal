// What the window says about updates of the app, from the two that look for
// them: the app's own updater, which installs, and the daemon, which only
// knows what is out. No React in here, and no imports that run, so node runs
// its tests as it is.
import type { SettingsUpdate } from "./api";

/** The app updater's state. Mirrors view() in src-tauri/src/updates.rs. */
export interface AppUpdate {
  /** Counts changes: a lower one is older. */
  rev: number;
  /** A release build, with an updater. A development build has none. */
  release: boolean;
  /** The app's own version. */
  version: string;
  /** The newer signed release it can install. */
  waiting: string | null;
  checking: boolean;
  /** When a check last got an answer, in unix seconds. */
  checked: number | null;
  check_error: string | null;
  /** The install under way. */
  step: "checking" | "downloading" | "installing" | "reopening" | null;
  got: number;
  total: number | null;
  install_error: string | null;
}

export interface UpdateView {
  /** The release that's out, in a warn chip. */
  chip?: string;
  /** Where an install is. */
  status?: string;
  /** How much of the download is here, 0 to 1; null when there's none or its size isn't known. */
  progress: number | null;
  /** Nothing newer, as far as the last check saw. */
  newest: boolean;
  /** What else there is to know; above all, why a release that's out can't be installed. */
  note?: string;
  error?: string;
  /** What the button does, or is doing (busy): install the app's update, or restart a daemon that still runs the old one. */
  action?: "install" | "restart";
  button?: string;
  /** An install runs: nothing else can start. */
  busy: boolean;
}

/** Versions come with a v from the daemon and without one from the app. */
export const plain = (v: string) => v.replace(/^v/, "");

/** Orders two releases as semver does (alpha.10 is after alpha.9, a release after its alphas); 0 if either isn't one. */
export function compareVersions(a: string, b: string): number {
  const [x, y] = [a, b].map((v) => /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$/.exec(v));
  if (!x || !y) return 0;
  for (const i of [1, 2, 3]) if (x[i] !== y[i]) return Number(x[i]) - Number(y[i]);
  if (!x[4] || !y[4]) return x[4] ? -1 : y[4] ? 1 : 0;
  const [p, q] = [x[4].split("."), y[4].split(".")];
  for (let i = 0; i < Math.min(p.length, q.length); i++) {
    if (p[i] === q[i]) continue;
    const [n, m] = [p[i], q[i]].map((s) => (/^\d+$/.test(s) ? Number(s) : null));
    if (n !== null && m !== null) return n - m;
    if (n !== null || m !== null) return n !== null ? -1 : 1;
    return p[i] < q[i] ? -1 : 1;
  }
  return p.length - q.length;
}

function stepText(a: AppUpdate, progress: number | null): string {
  const what = a.waiting ? ` ${a.waiting}` : "";
  switch (a.step) {
    case "downloading":
      // Rounded down: 100% means it's all here.
      if (progress !== null) return `downloading${what} · ${Math.floor(progress * 100)}%`;
      return a.got >= 1e6 ? `downloading${what} · ${Math.floor(a.got / 1e6)} MB` : `downloading${what}…`;
    case "installing":
      return `installing${what}…`;
    case "reopening":
      return "reopening Portal…";
    default:
      return "looking for the newest release…";
  }
}

/**
 * What to show for the app. daemon is the daemon's side when it came with the
 * app, so that the app is what updates it; null when it updates on its own.
 * The app's updater has the last word on what can be installed: a release only
 * the daemon knows about gets a reason instead of a button.
 */
export function appUpdateView(
  a: AppUpdate,
  daemon: Pick<SettingsUpdate, "version" | "latest" | "newer" | "checked" | "error"> | null,
): UpdateView {
  const none: UpdateView = { progress: null, newest: false, busy: false };
  const out = daemon?.newer && daemon.latest ? plain(daemon.latest) : null;

  if (!a.release) {
    const note = "This is a development build of the app: it doesn't install updates.";
    return { ...none, chip: out ? `${out} is out` : undefined, newest: !out && !!daemon?.latest, note, error: daemon?.error && `Couldn't check for updates: ${daemon.error}` };
  }
  if (a.step) {
    const progress = a.step === "downloading" && a.total ? Math.min(1, a.got / a.total) : null;
    return { ...none, status: stepText(a, progress), progress, action: "install", button: a.waiting ? `Update Portal to ${a.waiting}` : "Update Portal", busy: true };
  }

  const error = a.install_error ? `Portal wasn't updated. ${a.install_error}` : a.check_error ? `Couldn't check for updates. ${a.check_error}` : undefined;
  if (a.waiting) {
    return { ...none, chip: `${a.waiting} is ready`, action: "install", button: a.install_error ? "Try again" : `Update Portal to ${a.waiting}`, error };
  }
  // The app is up to date, and the daemon it started isn't: it wasn't
  // restarted after the app's last update.
  if (daemon && compareVersions(daemon.version, a.version) < 0) {
    return {
      ...none,
      note: `The app is ${a.version} already, but its daemon still runs ${plain(daemon.version)}.`,
      action: "restart",
      button: "Restart the daemon",
      error,
    };
  }
  if (out && compareVersions(out, a.version) > 0) {
    const chip = `${out} is out`;
    if (a.checking) return { ...none, chip, status: "looking for it…", error };
    // The daemon saw it after the app last looked.
    const missed = a.checked === null || a.checked * 1000 < Date.parse(daemon?.checked ?? "") - 60_000;
    const note = a.check_error
      ? "The app couldn't get it, so there's nothing to install yet. It tries again by itself."
      : missed
        ? "The app hasn't looked for it yet: Check now gets it."
        : "The app's download isn't there yet. That can take a few minutes after a release: check again then.";
    return { ...none, chip, note, error };
  }
  if (daemon && compareVersions(daemon.version, a.version) > 0) {
    return { ...none, note: `The app is ${a.version}: this daemon comes from a newer copy of Portal.`, error };
  }
  return { ...none, newest: !a.check_error && a.checked !== null, error };
}

/** The sidebar's mark next to Settings. */
export function updateMark(a: AppUpdate | null): { text: string; title: string } | null {
  if (a?.step) return { text: "updating", title: "Portal is updating" };
  if (a?.waiting) return { text: "update", title: `Portal ${a.waiting} is ready to install` };
  return null;
}
