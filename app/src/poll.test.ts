import assert from "node:assert/strict";
import { test } from "node:test";
import { poll } from "./poll.ts";

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

test("a slow answer is waited for, not asked for again", async () => {
  let open = 0;
  let most = 0;
  let asked = 0;
  const stop = poll(async () => {
    asked++;
    most = Math.max(most, ++open);
    await sleep(40);
    open--;
    if (asked === 1) throw new Error("away"); // and an error doesn't end it
  }, 5);
  await sleep(200);
  stop();
  assert.equal(most, 1);
  assert.ok(asked >= 2, `asked ${asked} times`);
  const then = asked;
  await sleep(100);
  assert.equal(asked, then, "it stopped");
});
