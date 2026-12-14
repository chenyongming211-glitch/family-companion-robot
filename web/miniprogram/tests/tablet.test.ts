import test from "node:test";
import assert from "node:assert/strict";
import { Api } from "../src/api.ts";
import { familyPage } from "../src/family-page.ts";

const id = "dev_" + "a".repeat(32),
  key = "a".repeat(64),
  token = "b".repeat(64),
  session = "d".repeat(32);
let definition: any;
(globalThis as any).Page = (d: any) => (definition = d);
await import("../src/pages/study/study.ts");
const state: any = {};
let storage: any,
  requests: any[],
  modal: any,
  socket: any,
  mic: any,
  listeners: any = {},
  auth: any,
  sources: any[],
  starts: number,
  stops: number;
const platform: any = {
  request: (opts: any) => requests.push(opts),
  showModal: (opts: any) => (modal = opts),
  setStorageSync: (_: string, value: any) => (storage = value),
  getStorageSync: () => storage,
  removeStorageSync: () => (storage = undefined),
  authorize: (opts: any) => (auth = opts),
  getRecorderManager: () => mic,
  createWebAudioContext: () => ({
    state: "running",
    currentTime: 2,
    destination: {},
    close: async () => {},
    createBuffer: (n: number, size: number, rate: number) => {
      assert.deepEqual([n, size, rate], [1, 1440, 24000]);
      const raw = new Float32Array(size);
      return { getChannelData: () => raw, duration: 0.06 };
    },
    createBufferSource: () => {
      const s: any = {
        start: (at: number) => (s.at = at),
        stop: () => s.onended?.(),
        connect: () => {},
      };
      sources.push(s);
      return s;
    },
  }),
  connectSocket: (opts: any) =>
    (socket = {
      opts,
      sent: [],
      onMessage(fn: any) {
        this.msg = fn;
      },
      onOpen(fn: any) {
        this.open = fn;
      },
      onClose(fn: any) {
        this.closed = fn;
      },
      onError(fn: any) {
        this.error = fn;
      },
      close() {
        this.done = true;
      },
      send(o: any) {
        this.sent.push(o.data);
        o.success?.();
      },
    }),
};
function page(def: any) {
  (globalThis as any).wx = platform;
  (globalThis as any).getApp = () => state;
  state.familyApi = new Api(platform);
  starts = stops = 0;
  auth = socket = modal = null;
  sources = [];
  requests = [];
  storage = { device_id: id, credential: key };
  mic = {
    start(o: any) {
      starts++;
      assert.equal(o.sampleRate, 16000);
      assert.equal(o.format, "PCM");
    },
    stop() {
      stops++;
    },
  };
  for (const name of ["Start", "Stop", "Error", "FrameRecorded", "InterruptionBegin"])
    mic["on" + name] = (fn: any) => (listeners[name] = fn);
  const p = {
    ...def,
    data: { ...def.data },
    setData(o: any) {
      Object.assign(this.data, o);
    },
  };
  p.onLoad({});
  p.onShow();
  return p;
}
const tick = () => new Promise<void>((r) => setImmediate(r));
test("login needs a session cookie", async () => {
  const api = new Api({ request: (o: any) => o.success({ statusCode: 200, data: { ok: true } }) });
  await assert.rejects(api.login("parent", "sample"), /登录凭据/);
});
async function family() {
  const p = page(familyPage("home"));
  storage = undefined;
  const pending = p.api.login("a", "b");
  requests.shift().success({ statusCode: 200, data: {}, cookies: ["management_family=x"] });
  await pending;
  p.setData({
    loggedIn: true,
    username: "name",
    familyIndex: 0,
    families: [{ id: "f", name: "家庭", canAddDevices: true }],
    devices: [{ id: "secret" }],
  });
  return p;
}
test("parent binds the current tablet then exits management", async () => {
  const p = await family();
  p.manageTablet();
  const list = requests.shift();
  assert.match(list.url, /family\/tablets$/);
  list.success({ statusCode: 200, data: { tablets: [] } });
  await tick();
  modal.success({ confirm: true });
  await tick();
  const bind = requests.shift();
  assert.deepEqual(bind.data, { family_id: "f" });
  bind.success({
    statusCode: 200,
    data: { device_id: id, credential: key },
    cookies: ["management_family=; Max-Age=0"],
  });
  await tick();
  assert.deepEqual(storage, { device_id: id, credential: key });
  assert.equal(p.api.authenticated, false);
  assert.equal(p.data.username, "");
  assert.deepEqual(p.data.families, []);
  assert.deepEqual(p.data.devices, []);
  assert.equal(JSON.stringify(p.data).includes(key), false);
  p.onUnload();
});
test("revocation targets only confirmed family, not stale modal", async () => {
  const p = await family();
  storage = { device_id: id, credential: key };
  const open = async () => {
    p.manageTablet();
    requests
      .shift()
      .success({ statusCode: 200, data: { tablets: [{ family_id: "f", device_id: id }] } });
    await tick();
  };
  await open();
  p.data.familyIndex = -1;
  modal.success({ confirm: true });
  await tick();
  assert.equal(requests.length, 0, "stale family");
  p.data.familyIndex = 0;
  await open();
  modal.success({ confirm: true });
  await tick();
  const revoke = requests.shift();
  assert.equal(revoke.method, "DELETE");
  assert.ok(revoke.url.endsWith("/tablets/" + id));
  revoke.success({ statusCode: 200, data: {} });
  await tick();
  assert.equal(storage, undefined);
  p.onUnload();
});
const msg = (o: any) => socket.msg({ data: JSON.stringify({ session_id: session, ...o }) });
const ready = () => msg({ type: "ready", input_rate: 16000, output_rate: 24000, packet_samples: 1440 });
function openCall() {
  const p = page(definition);
  p.startCall();
  const ticket = requests.shift();
  assert.match(ticket.url, /^https:\/\/robot.songguoxue.com\/api\/tablet\/ticket$/);
  assert.equal(ticket.header.Authorization, "Bearer " + key);
  assert.equal(ticket.header.Cookie, undefined);
  ticket.success({ statusCode: 200, data: { ticket: token } });
  assert.equal(socket.opts.url, "wss://robot.songguoxue.com/api/tablet/live");
  assert.equal(socket.opts.header.Authorization, "Bearer " + token);
  assert.equal(starts, 0);
  ready();
  auth.success();
  listeners.Start();
  assert.equal(starts, 1);
  return p;
}
function frame(i: number) {
  const buf = new ArrayBuffer(2888),
    v = new DataView(buf);
  v.setUint32(0, 1);
  v.setUint32(4, i);
  v.setInt16(8, 16384, true);
  socket.msg({ data: buf });
}
const events = () => socket.sent.filter((x: any) => typeof x === "string").map(JSON.parse);
test("packetize fragmented microphone PCM, report only naturally ended ordered buffers", () => {
  const p = openCall();
  const b = new Uint8Array(1024);
  b[0] = 12;
  b[640] = 63;
  listeners.FrameRecorded({ frameBuffer: b.buffer });
  listeners.FrameRecorded({ frameBuffer: new ArrayBuffer(256) });
  assert.deepEqual(
    socket.sent.map((x: any) => x.byteLength),
    [644, 644],
  );
  assert.equal(new DataView(socket.sent[1]).getUint32(0), 1);
  assert.equal(new Uint8Array(socket.sent[1])[4], 63);
  msg({ type: "begin", id: 1 });
  frame(0);
  frame(1);
  msg({ type: "end", id: 1 });
  assert.equal(sources[0].buffer.getChannelData(0)[0], 0.5);
  assert.ok(sources[1].at > sources[0].at);
  assert.ok(
    events().every((e: any) => e.completed === 0),
    "not yet played",
  );
  sources[1].onended();
  assert.ok(
    events().every((e: any) => e.completed === 0),
    "ordered callbacks",
  );
  sources[0].onended();
  assert.deepEqual(events().at(-1), {
    session_id: session,
    type: "receipt",
    basis: "wechat_audio_ended",
    terminal: "played",
    id: 1,
    completed: 2880,
    accepted: 2880,
  });
  p.endCall();
  assert.equal(stops, 1);
  listeners.Stop({});
  assert.equal(socket.done, true);
});
test("drain pending samples before next reply, stop never credits audio", () => {
  const p = openCall();
  msg({ type: "begin", id: 1 });
  frame(0);
  msg({ type: "drain", id: 1, sent: 1440 });
  sources[0].onended();
  assert.equal(events().at(-1).terminal, "drained");
  msg({ type: "begin", id: 2 });
  const n = events().length;
  p.onHide();
  listeners.Stop({});
  assert.equal(events().filter((e: any) => e.terminal === "played").length, 0);
  assert.ok(socket.done && !p.data.calling && events().length <= n + 1);
});
test("wrong sequence, wrong session and socket loss release recording", () => {
  for (const mode of ["gap", "session", "disconnect", "hide"]) {
    const p = openCall();
    msg({ type: "begin", id: 1 });
    frame(0);
    if (mode === "gap") frame(2);
    else if (mode === "session") msg({ type: "end", id: 1, session_id: "wrong" });
    else if (mode === "hide") p.onHide();
    else socket.closed();
    assert.equal(stops, 1, mode);
    assert.ok(!events().some((e: any) => e.completed > 0), "stop cannot count as played");
    listeners.Stop({});
    p.onUnload();
  }
});
test("late ticket, denied microphone and revoked credentials do not start recording", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const p = page(definition);
  p.startCall();
  p.onHide();
  requests.shift().success({ statusCode: 200, data: { ticket: token } });
  assert.ok(!socket, "late ticket must not connect");
  p.onShow();
  p.startCall();
  requests.shift().success({ statusCode: 200, data: { ticket: token } });
  ready();
  auth.fail();
  assert.ok(socket.done);
  assert.equal(starts, 0);
  p.startCall();
  requests.shift().success({ statusCode: 401, data: {} });
  assert.equal(storage, undefined);
  assert.equal(p.data.calling, false);
  p.onUnload();
});

test("missing playback callback is unknown and releases the call", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const p = openCall();
  listeners.FrameRecorded({ frameBuffer: new ArrayBuffer(640) });
  msg({ type: "begin", id: 1 });
  frame(0);
  msg({ type: "end", id: 1 });
  t.mock.timers.tick(5000);
  const closed = socket.done;
  p.endCall();
  listeners.Stop({});
  assert.ok(closed, "unconfirmed playback must not hang");
  assert.ok(!events().some((e: any) => e.completed > 0), "never invent a receipt");
});
test("late stop and socket callbacks cannot disturb a new call", () => {
  const p = openCall();
  msg({ type: "begin", id: 1 });
  frame(0);
  const old = socket,
    source = sources[0],
    ended = source.onended;
  p.onHide();
  listeners.Stop({});
  p.onShow();
  p.startCall();
  requests.shift().success({ statusCode: 200, data: { ticket: token } });
  ready();
  auth.success();
  listeners.Start();
  old.closed();
  old.msg({ data: "{" });
  ended();
  assert.equal(p.data.calling, true);
  assert.equal(socket.sent.length, 0);
  assert.equal(starts, 2);
  p.onHide();
  listeners.Stop({});
});
test("full queue fails safely, and a bad rate never acquires microphone", () => {
  const p = openCall();
  msg({ type: "begin", id: 1 });
  for (let i = 0; i < 6; i++) frame(i);
  assert.equal(stops, 1);
  listeners.Stop({});
  auth = null;
  p.startCall();
  requests.shift().success({ statusCode: 200, data: { ticket: token } });
  msg({ type: "ready", input_rate: 8000, output_rate: 24000, packet_samples: 1440 });
  assert.equal(auth, null);
  assert.equal(p.data.calling, false);
});
test("management login and self-test cannot record into a call", () => {
  const p = page(definition);
  p.api.cookie = "management_family=x";
  p.startCall();
  assert.equal(requests.length, 0);
  p.api.clear();
  p.data.testing = true;
  p.startCall();
  assert.equal(requests.length, 0);
  p.onUnload();
});
test("switching family cannot overwrite the local tablet binding", async () => {
  const p = await family();
  storage = { device_id: id, credential: key };
  const task = p.manageTablet();
  requests.shift().success({ statusCode: 200, data: { tablets: [] } });
  await tick();
  assert.ok(!modal, "cannot bind a second family");
  await task;
  assert.match(p.data.error, /原家庭/);
  assert.equal(storage.credential, key);
});
test("late parent response after hiding never stores the terminal key", async () => {
  const p = await family();
  const task = p.manageTablet();
  requests.shift().success({ statusCode: 200, data: { tablets: [] } });
  await tick();
  modal.success({ confirm: true });
  await tick();
  p.onHide();
  requests
    .shift()
    .success({
      statusCode: 200,
      data: { device_id: id, credential: key },
      cookies: ["management_family=; Max-Age=0"],
    });
  await task;
  assert.equal(storage, undefined);
  assert.equal(p.data.loggedIn, false, "no management data on hidden bind");
});

test("a lost bind response still ends the parent login and clears private data", async () => {
  const p = await family();
  const task = p.manageTablet();
  requests.shift().success({ statusCode: 200, data: { tablets: [] } });
  await tick();
  modal.success({ confirm: true });
  await tick();
  requests.shift().fail();
  await task;
  assert.equal(p.api.authenticated, false, "lost response left management active");
  assert.equal(p.data.username, "");
  assert.equal(p.data.loggedIn, false);
  assert.deepEqual(p.data.devices, []);
  assert.match(p.data.error, /重新登录/);
  p.onUnload();
});
test("an older failed bind does not clear a new login", async () => {
  const p = await family();
  const task = p.manageTablet();
  requests.shift().success({ statusCode: 200, data: { tablets: [] } });
  await tick();
  modal.success({ confirm: true });
  await tick();
  const stale = requests.shift();
  const fresh = p.api.login("bob", "sample");
  requests.shift().success({ statusCode: 200, data: {}, cookies: ["management_family=y"] });
  await fresh;
  stale.fail();
  await task;
  assert.equal(p.api.authenticated, true);
  assert.equal(p.data.error, "");
  p.onUnload();
});

test("hiding during a prior bind preserves the newer parent session", async () => {
  const p = await family();
  const task = p.manageTablet();
  requests.shift().success({ statusCode: 200, data: { tablets: [] } });
  await tick();
  modal.success({ confirm: true });
  await tick();
  const stale = requests.shift();
  const fresh = p.api.login("bob", "sample");
  requests.shift().success({ statusCode: 200, data: {}, cookies: ["management_family=y"] });
  await fresh;
  p.onHide();
  stale.fail();
  await task;
  assert.equal(p.api.authenticated, true, "an old bind cannot sign out another parent");
  p.onUnload();
});

test("the stop control stays available while recording even if storage disappears", () => {
  const p = page(definition);
  p.startCall();
  requests.shift().success({ statusCode: 200, data: { ticket: token } });
  ready();
  storage = undefined;
  auth.success();
  listeners.Start();
  const visible = p.data.bound && p.data.calling;
  p.endCall();
  listeners.Stop({});
  assert.ok(visible, "stop button unavailable during recording");
});
