import assert from "node:assert/strict";
import { test } from "node:test";
import { relayURL } from "./relayurl.ts";

test("a relay's address, however it's typed", () => {
  assert.equal(relayURL("relay.example.com"), "https://relay.example.com");
  assert.equal(relayURL("  https://Relay.example.com/ "), "https://relay.example.com");
  assert.equal(relayURL("relay.example.com:8443"), "https://relay.example.com:8443");
  assert.equal(relayURL("http://127.0.0.1:8740"), "http://127.0.0.1:8740");
  assert.equal(relayURL("http://localhost:8740"), "http://localhost:8740");
});

test("what isn't one", () => {
  for (const s of ["", "relay", "7-guitar-ocean", "http://relay.example.com", "ftp://relay.example.com", "https://me:pw@relay.example.com", "two words.com"]) {
    assert.equal(relayURL(s), null, s);
  }
});
