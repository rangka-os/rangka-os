"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../events.js");
const A = global.RangkaApp;

function fakeES() {
  const made = [];
  class ES {
    constructor(url, opts) { this.url = url; this.opts = opts; this.readyState = 0; this.handlers = {}; this.closed = false; made.push(this); }
    addEventListener(t, fn) { (this.handlers[t] = this.handlers[t] || []).push(fn); }
    close() { this.closed = true; this.readyState = 2; }
    emit(t, data) { (this.handlers[t] || []).forEach((fn) => fn({ data: JSON.stringify(data) })); }
  }
  return { ES, made };
}

test("one stream for every listener: opened by the first, closed by the last", () => {
  const { ES, made } = fakeES();
  const bus = A.createEvents(ES, "/api/v1/events");
  assert.strictEqual(bus.state(), "off");
  const got = [];
  const off1 = bus.on("notice", (d) => got.push("n:" + d.id));
  const off2 = bus.on("timeline", (d) => got.push("t:" + d.name));
  const off3 = bus.on("timeline", (d) => got.push("t2:" + d.name));
  assert.strictEqual(made.length, 1, "one EventSource however many listen");
  assert.strictEqual(made[0].url, "/api/v1/events");
  assert.strictEqual(bus.state(), "connecting");
  made[0].onopen();
  assert.strictEqual(bus.state(), "live");
  made[0].emit("notice", { id: "ntc_1" });
  made[0].emit("timeline", { model: "deal", name: "D-1" });
  assert.deepStrictEqual(got, ["n:ntc_1", "t:D-1", "t2:D-1"]);
  assert.strictEqual(made[0].handlers.timeline.length, 1, "one browser listener per type");
  off2(); off2();
  made[0].emit("timeline", { name: "D-2" });
  assert.deepStrictEqual(got.slice(3), ["t2:D-2"]);
  off1(); off3();
  assert.ok(made[0].closed, "the last listener closes the stream");
  assert.strictEqual(bus.state(), "off");
});

test("a stream the browser gives up (409 realtime_poll) is off: views poll; a retrying one is connecting", () => {
  const { ES, made } = fakeES();
  const bus = A.createEvents(ES, "/e");
  const states = [];
  bus.onState((s) => states.push(s));
  bus.on("notice", () => {});
  made[0].readyState = 0;
  made[0].onerror();
  assert.strictEqual(bus.state(), "connecting");
  made[0].onopen();
  made[0].readyState = 2;
  made[0].onerror();
  assert.strictEqual(bus.state(), "off");
  assert.deepStrictEqual(states, ["connecting", "live", "off"]);
  // restart (another person or organisation) opens a new one
  bus.restart();
  assert.strictEqual(made.length, 2);
  assert.strictEqual(bus.state(), "connecting");
});

test("without EventSource the bus is off and listeners still register", () => {
  const bus = A.createEvents(undefined, "/e");
  const off = bus.on("notice", () => {});
  assert.strictEqual(bus.state(), "off");
  off();
  assert.ok(A.events && typeof A.events.on === "function");
});

test("session_end (contract 0114 §4): listeners are told, the stream closes and stays closed until restart", () => {
  const { ES, made } = fakeES();
  const bus = A.createEvents(ES, "/api/v1/events");
  let ended = 0;
  const offEnd = bus.onEnd(() => { ended++; });
  bus.on("notice", () => {});
  made[0].onopen();
  made[0].emit("session_end", {});
  assert.strictEqual(ended, 1);
  assert.strictEqual(made[0].closed, true);
  assert.strictEqual(bus.state(), "off");
  // a new listener does not reopen it: the session is gone
  const off2 = bus.on("timeline", () => {});
  assert.strictEqual(made.length, 1);
  // signed in again: restart opens a new stream
  bus.restart();
  assert.strictEqual(made.length, 2);
  assert.strictEqual(bus.state(), "connecting");
  offEnd();
  made[1].emit("session_end", {});
  assert.strictEqual(ended, 1, "an unsubscribed listener is not told");
  off2();
});
