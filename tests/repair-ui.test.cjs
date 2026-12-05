// Exercise the real dialog controller without a browser/server. This small DOM
// adapter models only events, focus, form fields and text/attributes used here;
// browser layout and native dialog behavior still need a browser smoke test.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const vm = require("node:vm");

class Element {
  constructor() {
    this.events = new Map(); this.attrs = new Map(); this.nodes = new Map();
    this.value = ""; this.textContent = ""; this.dataset = {}; this.open = false;
    this.classList = { toggle() {} };
  }
  set innerHTML(html) {
    for (const [, id] of html.matchAll(/\bid="([^"]+)"/g)) this.nodes.set(id, new Element());
    this.steps = [new Element(), new Element(), new Element()];
  }
  addEventListener(name, fn) { this.events.set(name, fn); }
  async emit(name, extra = {}) { return this.events.get(name)?.({ preventDefault() {}, ...extra }); }
  querySelector(selector) { return this.nodes.get(selector.slice(1)); }
  querySelectorAll() { return this.steps; }
  setAttribute(name, value) { this.attrs.set(name, value); }
  removeAttribute(name) { this.attrs.delete(name); }
  setCustomValidity(message) { this.validationMessage = message; }
  reportValidity() { this.validityReported = true; }
  focus() { this.focused = true; }
  showModal() { this.open = true; }
  close() { this.open = false; this.emit("close"); }
}

function fixture(initial = { phase: "idle", host: "192.168.1.135" }) {
  const document = new Element();
  let dialog;
  const opener = new Element();
  opener.closest = (selector) => selector === ".repair-open" ? opener : null;
  document.createElement = () => new Element();
  document.body = { append(el) { dialog = el; } };
  document.querySelector = () => opener;
  let current = initial;
  let responseError = false;
  let interval;
  const requests = [];
  vm.runInNewContext(readFileSync(join(__dirname, "../ui/repair.js"), "utf8"), {
    document, AbortSignal, Date, Set,
    setInterval(fn) { interval = fn; return 1; }, clearInterval() { interval = undefined; },
    async fetch(path, options = {}) {
      requests.push({ path, ...options });
      if (responseError) throw new Error("offline");
      return { ok: true, async json() { return { ...current }; } };
    },
  });
  return {
    get dialog() { return dialog; }, requests,
    node(id) { return dialog.nodes.get(id); },
    set state(value) { current = value; },
    set offline(value) { responseError = value; },
    open() { return document.emit("click", { target: opener }); },
    tick() { return interval?.(); },
    submit() { return dialog.nodes.get("repair-form").emit("submit"); },
    dismiss() { return dialog.nodes.get("repair-secondary").emit("click"); },
  };
}

test("status refresh preserves a bridge IP being edited", async () => {
  const f = fixture();
  await f.open();
  assert.equal(f.node("repair-host").value, "192.168.1.135");
  f.node("repair-host").value = "192.168.1.136";
  await f.node("repair-host").emit("input");
  await f.tick();
  assert.equal(f.node("repair-host").value, "192.168.1.136");
});

test("pairing displays link-button guidance and cancellation uses the job ID", async () => {
  const f = fixture();
  await f.open();
  f.state = { id: "42", phase: "waiting", host: "192.168.1.135", certificateChanged: true,
    message: "Briefly press the link button now.", deadline: new Date(Date.now() + 90000).toISOString() };
  await f.submit();
  assert.equal(JSON.parse(f.requests.at(-1).body).host, "192.168.1.135");
  assert.equal(f.node("repair-heading").textContent, "Press the bridge link button now");
  assert.equal(f.node("repair-status").attrs.get("aria-busy"), "false");
  assert.equal(f.node("repair-host").disabled, true);
  assert.equal(f.node("repair-certificate").hidden, false);
  assert.match(f.node("repair-countdown").textContent, /Time remaining:/);
  f.state = { id: "42", phase: "cancelled", message: "Previous pairing kept." };
  await f.dismiss();
  assert.equal(f.requests.at(-1).path, "/api/bridge/repair/cancel");
  assert.equal(JSON.parse(f.requests.at(-1).body).id, "42");
  assert.equal(f.node("repair-heading").textContent, "Repair cancelled");
  assert.equal(f.node("repair-host").disabled, false);
});

test("public IPs and URLs never send a pairing request", async () => {
  for (const host of ["8.8.8.8", "127.0.0.1", "https://192.168.1.135", "192.168.1.135:443"]) {
    const f = fixture();
    await f.open();
    f.node("repair-host").value = host;
    await f.submit();
    assert.equal(f.requests.length, 1);
    assert.equal(f.node("repair-host").validityReported, true);
  }
});

test("reopening an active job restores progress and successful status", async () => {
  const f = fixture({ id: "9", phase: "waiting", host: "192.168.1.135" });
  await f.open();
  assert.equal(f.node("repair-secondary").textContent, "Cancel repair");
  f.state = { id: "9", phase: "succeeded", host: "192.168.1.135", message: "Bridge connection restored." };
  await f.tick();
  assert.equal(f.node("repair-heading").textContent, "Connection restored");
  assert.equal(f.node("repair-start").hidden, true);
  await f.dismiss();
  assert.equal(f.dialog.open, false);
  const count = f.requests.length;
  await f.tick();
  assert.equal(f.requests.length, count);
});

test("a lost cancellation response never claims the job was cancelled", async () => {
  const f = fixture({ id: "9", phase: "waiting", host: "192.168.1.135" });
  await f.open();
  f.offline = true;
  await f.dismiss();
  assert.equal(f.node("repair-heading").textContent, "Press the bridge link button now");
  assert.match(f.node("repair-message").textContent, /Cancellation has not been confirmed/);
});
