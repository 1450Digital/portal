// Run with `npm test -w app` (node's own test runner).
import assert from "node:assert/strict";
import { test } from "node:test";
import { type AppUpdate, appUpdateView, compareVersions, updateMark } from "./updates.ts";

const app = (a: Partial<AppUpdate> = {}): AppUpdate => ({
  rev: 1,
  release: true,
  version: "0.1.0-alpha.9",
  waiting: null,
  checking: false,
  checked: 1797000000,
  check_error: null,
  step: null,
  got: 0,
  total: null,
  install_error: null,
  ...a,
});
const old = { version: "v0.1.0-alpha.9" };
const sees10 = { ...old, latest: "v0.1.0-alpha.10", newer: true };

test("versions compare as releases do", () => {
  const order = ["0.1.0-alpha", "0.1.0-alpha.9", "v0.1.0-alpha.10", "0.1.0-beta.1", "0.1.0", "0.1.1-alpha.1", "0.2.0", "1.0.0"];
  for (let i = 0; i < order.length; i++)
    for (let j = 0; j < order.length; j++) assert.equal(Math.sign(compareVersions(order[i], order[j])), Math.sign(i - j), `${order[i]} ${order[j]}`);
  assert.equal(compareVersions("v0.1.0", "0.1.0"), 0);
  // Not a release: there's nothing to say about it.
  assert.equal(compareVersions("4001d8d-dirty", "0.1.0"), 0);
});

test("a release the updater has gets a button, whatever the daemon says", () => {
  for (const daemon of [null, old, sees10, { ...old, error: "timeout" }]) {
    const v = appUpdateView(app({ waiting: "0.1.0-alpha.10" }), daemon);
    assert.equal(v.action, "install");
    assert.equal(v.button, "Update Portal to 0.1.0-alpha.10");
    assert.equal(v.chip, "0.1.0-alpha.10 is ready");
    assert.equal(v.error, undefined);
    assert.equal(v.newest, false);
  }
});

test("a release only the daemon sees says why there's no button", () => {
  const behind = appUpdateView(app(), sees10);
  assert.equal(behind.chip, "0.1.0-alpha.10 is out");
  assert.equal(behind.action, undefined);
  assert.match(behind.note!, /isn't there yet/);
  assert.equal(behind.newest, false);

  assert.match(appUpdateView(app({ checked: null }), sees10).note!, /Check now gets it/);
  const later = new Date((1797000000 + 3600) * 1000).toISOString();
  assert.match(appUpdateView(app(), { ...sees10, checked: later }).note!, /Check now gets it/);
  const looking = appUpdateView(app({ checking: true }), sees10);
  assert.equal(looking.status, "looking for it…");
  assert.equal(looking.note, undefined);

  const offline = appUpdateView(app({ check_error: "No network." }), sees10);
  assert.equal(offline.chip, "0.1.0-alpha.10 is out");
  assert.match(offline.note!, /couldn't get it/);
  assert.equal(offline.error, "Couldn't check for updates. No network.");
});

test("no chip ever stands without a button or a reason", () => {
  const apps = [app(), app({ release: false }), app({ waiting: "0.1.0-alpha.10" }), app({ check_error: "x" }), app({ checked: null }), app({ install_error: "x" })];
  const daemons = [null, old, sees10, { ...old, error: "x" }, { version: "v0.1.0-alpha.8", latest: "v0.1.0-alpha.9", newer: true }];
  for (const a of apps)
    for (const d of daemons) {
      const v = appUpdateView(a, d);
      if (v.chip) assert.ok(v.button || v.note || v.status, JSON.stringify([a, d, v]));
      if (v.newest) assert.ok(!v.chip && !v.button, JSON.stringify([a, d, v]));
    }
});

test("an old daemon in an updated app is restarted, not updated", () => {
  const stale = { version: "v0.1.0-alpha.8", latest: "v0.1.0-alpha.9", newer: true };
  const v = appUpdateView(app(), stale);
  assert.equal(v.action, "restart");
  assert.equal(v.chip, undefined);
  assert.match(v.note!, /0\.1\.0-alpha\.9 already, but its daemon still runs 0\.1\.0-alpha\.8/);
  // A newer app waits: installing it restarts the daemon too.
  assert.equal(appUpdateView(app({ waiting: "0.1.0-alpha.10" }), stale).action, "install");
});

test("a daemon newer than the app is left alone", () => {
  const v = appUpdateView(app(), { version: "v0.1.0-alpha.10", latest: "v0.1.0-alpha.10", newer: false });
  assert.match(v.note!, /The app is 0\.1\.0-alpha\.9: .* newer copy/);
  assert.equal(v.newest, false);
  assert.equal(v.action, undefined);
  assert.equal(v.chip, undefined);
});

test("nothing newer, only when a check said so", () => {
  assert.equal(appUpdateView(app(), old).newest, true);
  assert.equal(appUpdateView(app({ checked: null }), old).newest, false);
  const failed = appUpdateView(app({ check_error: "No network." }), old);
  assert.equal(failed.newest, false);
  assert.equal(failed.error, "Couldn't check for updates. No network.");
  // The daemon's trouble doesn't matter once the updater has an answer.
  assert.equal(appUpdateView(app(), { ...old, error: "timeout" }).error, undefined);
});

test("an install shows each step, and one at a time", () => {
  const at = (a: Partial<AppUpdate>) => appUpdateView(app({ waiting: "0.1.0-alpha.10", ...a }), sees10);
  assert.equal(at({ step: "checking" }).status, "looking for the newest release…");
  const half = at({ step: "downloading", got: 10_399_999, total: 20_800_000 });
  assert.equal(half.status, "downloading 0.1.0-alpha.10 · 49%");
  assert.ok(half.progress! > 0.49 && half.progress! < 0.5);
  assert.equal(at({ step: "downloading", got: 0, total: 20_800_000 }).progress, 0);
  assert.equal(at({ step: "downloading", got: 12_400_000 }).status, "downloading 0.1.0-alpha.10 · 12 MB");
  assert.equal(at({ step: "downloading", got: 12_400_000 }).progress, null);
  assert.equal(at({ step: "installing" }).status, "installing 0.1.0-alpha.10…");
  assert.equal(at({ step: "reopening" }).status, "reopening Portal…");
  for (const step of ["checking", "downloading", "installing", "reopening"] as const) assert.equal(at({ step }).busy, true);
});

test("a failed install says why and can be tried again", () => {
  const v = appUpdateView(app({ waiting: "0.1.0-alpha.10", install_error: "The disk is full." }), sees10);
  assert.equal(v.error, "Portal wasn't updated. The disk is full.");
  assert.equal(v.button, "Try again");
  assert.equal(v.busy, false);
});

test("a development build never offers to install", () => {
  const v = appUpdateView(app({ release: false, version: "0.0.0", checked: null }), sees10);
  assert.equal(v.chip, "0.1.0-alpha.10 is out");
  assert.equal(v.action, undefined);
  assert.match(v.note!, /development build/);
});

test("the sidebar's mark", () => {
  assert.equal(updateMark(null), null);
  assert.equal(updateMark(app()), null);
  assert.equal(updateMark(app({ waiting: "0.1.0-alpha.10" }))?.text, "update");
  assert.equal(updateMark(app({ waiting: "0.1.0-alpha.10", step: "downloading" }))?.text, "updating");
});
