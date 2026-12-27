import test from "node:test";
import assert from "node:assert/strict";
import { photos, jpeg, jpegWithExif } from "./photo-fixture.ts";
import { readFileSync } from "node:fs";
import { request, type IncomingMessage } from "node:http";
import { Api } from "../src/api.ts";
import { familyPage } from "../src/family-page.ts";

const id = "dev_" + "a".repeat(32),
  key = "a".repeat(64),
  token = "b".repeat(64),
  session = "d".repeat(32);
let definition: any;
(globalThis as any).Page = (d: any) => (definition = d);
const useDist = process.env.XIAOMAN_STUDY_DIST === "1";
await import(useDist ? "../dist/pages/study/study.js" : "../src/pages/study/study.ts");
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
    setData(o: any, done?: Function) {
      Object.assign(this.data, o);
      done?.();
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
  assert.match(modal.content, /试用.*孩子.*确认.*上传.*单题照片/);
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
function frame(i: number, replyID = 1) {
  const buf = new ArrayBuffer(2888),
    v = new DataView(buf);
  v.setUint32(0, replyID);
  v.setUint32(4, i);
  v.setInt16(8, 16384, true);
  socket.msg({ data: buf });
}
const events = () => socket.sent.filter((x: any) => typeof x === "string").map(JSON.parse);
const status = (code: string) => msg({ type: "status", code });
function noteCall(t: test.TestContext) {
  const p = openCall();
  t.after(() => {
    p.endCall();
    listeners.Stop({});
  });
  return p;
}
test("call note follows the next turn and waits for ordered completion", (t) => {
  const p = noteCall(t);
  const idle = p.data.callNote;
  status("turn_failed");
  assert.match(p.data.callNote, /未完成|再说一遍/);
  status("listening");
  assert.match(p.data.callNote, /正在听/);
  status("thinking");
  assert.match(p.data.callNote, /正在想/);
  msg({ type: "begin", id: 1 });
  assert.match(p.data.callNote, /正在想/);
  frame(0);
  assert.match(p.data.callNote, /正在播放/);
  status("homework_idle");
  assert.match(p.data.callNote, /正在播放/);
  frame(1);
  msg({ type: "end", id: 1 });
  sources[1].onended();
  assert.match(p.data.callNote, /正在播放/);
  sources[0].onended();
  assert.equal(p.data.callNote, idle);
  status("input_too_long");
  assert.match(p.data.callNote, /分几句/);
  status("thinking");
  status("homework_idle");
  assert.equal(p.data.callNote, idle);
});
for (const [code, note] of [["thinking", "正在想"], ["turn_failed", "未完成"]] as const) {
  test("call note preserves " + code + " across old playback callbacks", (t) => {
    const p = noteCall(t);
    msg({ type: "begin", id: 1 });
    frame(0);
    if (code === "thinking") status(code);
    frame(1);
    msg({ type: "drain", id: 1, sent: 2880 });
    if (code === "turn_failed") {
      assert.match(p.data.callNote, /尾音/);
      status(code);
    }
    status("homework_idle");
    assert.ok(p.data.callNote.includes(note));
    sources[0].onended();
    sources[1].onended();
    assert.equal(events().at(-1).terminal, "drained");
    assert.ok(p.data.callNote.includes(note));
    msg({ type: "begin", id: 2 });
    msg({ type: "end", id: 2 });
    assert.match(p.data.callNote, /随时可以说话/);
  });
}
test("call note waits for recording and never hides permission or stop feedback", (t) => {
  const p = page(definition);
  t.after(() => {
    p.endCall();
    listeners.Stop({});
  });
  p.startCall();
  requests.shift().success({ statusCode: 200, data: { ticket: token } });
  ready();
  status("thinking");
  assert.match(p.data.callNote, /申请麦克风/);
  auth.success();
  status("thinking");
  assert.match(p.data.callNote, /打开麦克风/);
  listeners.Start();
  assert.match(p.data.callNote, /正在想/);
  msg({ type: "begin", id: 1 });
  status("listening");
  frame(0);
  assert.match(p.data.callNote, /正在听/);
  listeners.InterruptionBegin();
  status("thinking");
  assert.match(p.data.callNote, /结束录音/);
});
test("call note preserves drain timeout through disconnect and late completion", (t) => {
  const p = noteCall(t);
  msg({ type: "begin", id: 1 });
  frame(0);
  msg({ type: "drain", id: 1, sent: 1440 });
  status("drain_failed");
  const closedOnTimeout = !p.data.calling;
  socket.closed();
  socket.error();
  sources[0].onended();
  assert.match(p.data.callNote, /未收到播放完成确认/);
  assert.ok(closedOnTimeout);
  assert.equal(stops, 1);
  assert.ok(!events().some((e: any) => e.completed > 0));
});
test("call note never reports playback when scheduling the first buffer fails", (t) => {
  const create = platform.createWebAudioContext;
  t.mock.method(platform, "createWebAudioContext", () => {
    const audio = create();
    const source = audio.createBufferSource;
    audio.createBufferSource = () => ({ ...source(), start() { throw Error("schedule failed"); } });
    return audio;
  });
  const p = noteCall(t);
  const updates = t.mock.method(p, "setData");
  msg({ type: "begin", id: 1 });
  frame(0);
  assert.equal(p.data.calling, false);
  assert.match(p.data.callNote, /声音传输异常/);
  assert.ok(!updates.mock.calls.some(({ arguments: [fields] }) => fields.callNote?.includes("正在播放")));
  assert.ok(!events().some((e: any) => e.type === "receipt"));
});
test("call note keeps send failure on the last playback receipt", (t) => {
  const p = noteCall(t);
  msg({ type: "begin", id: 1 });
  frame(0);
  msg({ type: "end", id: 1 });
  socket.send = (o: any) => o.fail?.();
  sources[0].onended();
  assert.equal(p.data.calling, false);
  assert.match(p.data.callNote, /发送失败/);
});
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
for (const order of ["played", "pending", "progress", "thinking"]) {
  test("late drain acknowledges the same homework audio once: " + order, t => {
    const { p, connect } = homeworkPage(t);
    connect();
    respond(result);
    const original = p.data.homeworkNote;
    const drain = { type: "drain", id: 1, sent: 2880 };
    const finals = () => events().filter(e => e.type === "receipt" && e.terminal !== "progress");
    msg({ type: "begin", id: 1 });
    frame(0);
    frame(1);
    if (order !== "progress") msg({ type: "end", id: 1 });
    sources[1].onended();
    if (order !== "pending") sources[0].onended();
    if (order === "thinking") status("thinking");
    const updates = t.mock.method(p, "setData");
    msg(drain);
    const played = order === "played" || order === "thinking";
    if (played) assert.equal(updates.mock.calls.length, 0, "already finished playback must not refresh the page");
    if (order === "pending") {
      assert.match(p.data.callNote, /尾音/);
      const before = updates.mock.calls.length;
      msg(drain);
      assert.ok(p.data.calling, "repeated drain stopped playback before the pending tail ended");
      assert.equal(updates.mock.calls.length, before);
      assert.deepEqual(finals(), []);
      sources[0].onended();
    }
    const receipts = finals();
    assert.deepEqual(receipts.map(e => e.terminal), played ? ["played", "drained"] : ["drained"]);
    assert.deepEqual(receipts.at(-1), {
      type: "receipt", id: 1, basis: "wechat_audio_ended", session_id: session,
      terminal: "drained", accepted: 2880, completed: 2880,
    });
    const before = events();
    msg(drain);
    assert.ok(p.data.calling, "repeated drain ended the active call");
    assert.equal(stops, 0);
    assert.deepEqual(events(), before);
    assert.match(p.data.callNote, order === "thinking" ? /正在想/ : /随时可以说话/);
    assert.equal(p.data.homeworkNote, original);
    assert.equal(p.data.homeworkStatus, "ready");
    assert.equal(requests.length, 0);
    msg({ type: "begin", id: 2 });
    frame(0, 2);
    msg({ type: "end", id: 2 });
    sources[0].onended();
    assert.deepEqual(finals(), receipts);
    sources[2].onended();
    assert.equal(finals().at(-1).id, 2);
    assert.equal(finals().at(-1).terminal, "played");
  });
}

for (const bad of [{ id: 2 }, { sent: 0 }, { session_id: "another" }]) {
  test("late drain still rejects a contradictory " + Object.keys(bad)[0], t => {
    const p = noteCall(t);
    const drain = { type: "drain", id: 1, sent: 1440 };
    msg({ type: "begin", id: 1 });
    frame(0);
    msg(drain);
    sources[0].onended();
    const receipts = events().filter(e => e.type === "receipt");
    msg({ ...drain, ...bad });
    assert.equal(p.data.calling, false);
    assert.match(p.data.callNote, /传输异常/);
    assert.deepEqual(events().filter(e => e.type === "receipt"), receipts);
  });
}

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

for (const state of ["suspended", "closed"]) {
  for (const tail of ["end", "drain", "streaming", "out of order"]) {
    test("inactive player cannot acknowledge homework audio: " + state + " / " + tail, t => {
      const { p, connect } = homeworkPage(t);
      connect();
      respond(result);
      msg({ type: "begin", id: 1 });
      frame(0);
      frame(1);
      frame(2);
      sources[0].onended();
      assert.equal(events().at(-1).completed, 1440);
      if (tail === "drain") msg({ type: "drain", id: 1, sent: 4320 });
      else if (tail === "end") msg({ type: "end", id: 1 });
      if (tail === "end" || tail === "drain") sources[2].onended(); // Still waiting on the middle packet.
      const before = events().filter(e => e.type === "receipt");
      const context = p.call.context;
      context.state = state;
      const interrupted = sources[tail === "out of order" ? 2 : 1].onended;
      interrupted();
      assert.deepEqual(events().filter(e => e.type === "receipt"), before, "ambiguous callback credited audio");
      assert.equal(p.data.calling, false);
      assert.equal(stops, 1);
      assert.ok(socket.done);
      assert.match(p.data.callNote, /播放.*重新/);
      assert.equal(p.data.homeworkNote, "");
      context.state = "running";
      sources[1].onended();
      sources[2].onended();
      socket.closed();
      assert.deepEqual(events().filter(e => e.type === "receipt"), before);
      assert.equal(events().filter(e => e.type === "stop").length, 1);
    });
  }
}

test("duplicate completion cannot interrupt later playback while the player is suspended", t => {
  const p = noteCall(t);
  msg({ type: "begin", id: 1 });
  frame(0);
  frame(1);
  msg({ type: "end", id: 1 });
  sources[0].onended();
  p.call.context.state = "suspended";
  sources[0].onended();
  assert.equal(p.data.calling, true);
  assert.equal(events().at(-1).completed, 1440);
  p.call.context.state = "running";
  sources[1].onended();
  assert.equal(events().at(-1).terminal, "played");
  assert.equal(events().at(-1).completed, 2880);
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

const homeworkUrl = "https://robot.songguoxue.com/api/tablet/homework";
const empty = { status: "empty" };
const task = {
  status: "pending", ref: "private_ref", version: 1, photo_id: "c".repeat(32),
  task_id: "bbbbbbbb-bbbb-4000-8000-000000000000", request_id: "aaaaaaaa-aaaa-4000-8000-000000000000",
};
const result = { ...task, status: "ready", verdict: "correct", hint: "验算一下" };
const changed = () => msg({ type: "status", code: "homework_changed" });
const respond = (data: any, statusCode = 200) => requests.shift().success({ data, statusCode });
const uploaded = (req: any) => ({
  ...task, task_id: req.header["X-Homework-Task"], request_id: req.header["X-Homework-Request"],
});
function previewLoaded(p: any, path: string) {
  p.homeworkLoaded({ currentTarget: { dataset: { path } } });
}
function homeworkPage(t: any) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const p = page(definition);
  const removed: string[] = [], shots: any[] = [];
  const files = photos(platform, removed);
  let counter = 0;
  platform.chooseMedia = (opts: any) => shots.push(opts);
  platform.getRandomValues = ({ length, success }: any) => {
    const bytes = Uint8Array.from({ length }, () => ++counter);
    success({ randomValues: bytes.buffer });
  };
  platform.request = (options: any) => {
    requests.push(options);
    return { abort() { options.aborted = true; options.fail(); } };
  };
  const capture = async (loaded = true) => {
    const shot = shots.shift();
    p.onHide();  // the camera can take the page out of the foreground
    await shot.success({ type: "image", tempFiles: [{ tempFilePath: "wxfile://camera.jpg" }] });
    await p.onShow();
    if (loaded && p.data.homeworkPhoto) previewLoaded(p, p.data.homeworkPhoto);
  };
  const connectReady = (data: string) => {
    p.startCall();
    assert.match(requests[0].url, /tablet\/ticket$/);
    respond({ ticket: token });
    auth = null;
    socket.msg({ data });
    auth?.success();
    if (auth) {
      listeners.Start();
      listeners.FrameRecorded({ frameBuffer: new ArrayBuffer(640) });
    }
  };
  const connect = (homework: any = true, sid = session) => connectReady(JSON.stringify({
    type: "ready", input_rate: 16000, output_rate: 24000, packet_samples: 1440, session_id: sid, homework,
  }));
  t.after(() => {
    p.onUnload();
    listeners.Stop?.({});
    platform.request = (opts: any) => requests.push(opts);
  });
  return { p, shots, removed, capture, connect, connectReady, ...files };
}

const receiptPath = process.env.XIAOMAN_TABLET_RECEIPTS;
if (receiptPath) test("Go tablet homework receipts", async t => {
  assert.ok(useDist);
  const receipts = JSON.parse(readFileSync(receiptPath, "utf8"));
  assert.ok(Array.isArray(receipts) && receipts.length === 7);
  const { p, capture, connect, removed } = homeworkPage(t);
  p.takeHomework();
  await capture();
  const photo = p.data.homeworkPhoto;
  assert.ok(photo);
  const reply = (method: string, status: string) => {
    assert.deepEqual(requests.map(r => [r.method, r.url]), [[method, homeworkUrl]]);
    respond(receipts.shift());
    assert.equal(requests.length, 0);
    assert.equal(p.data.homeworkStatus, status);
    assert.equal(p.data.homeworkPhoto, photo);
    assert.ok(!removed.includes(photo));
  };
  connect();
  reply("GET", "empty");
  // Match hwTask and hwFirst independently of the server's receipts.
  const taskID = "c3bd0b43-e6ff-4b11-9b88-000000000001";
  const requestID = "c3bd0b43-e6ff-4b11-9b88-000000000002";
  t.mock.method(platform, "getRandomValues", ({ success }: any) => {
    const bytes = Buffer.from((taskID + requestID).replaceAll("-", ""), "hex");
    success({ randomValues: Uint8Array.from(bytes).buffer });
  });
  await p.checkHomework();
  assert.equal(requests[0].header["X-Homework-Task"], taskID);
  assert.equal(requests[0].header["X-Homework-Request"], requestID);
  for (const [index, note] of [
    "再检查一下（照片上的答案）\n想想总数",
    "做对了（你说的答案）\n结果正确",
    "再检查一下（你说的答案）\n再看一看组数",
  ].entries()) {
    if (index) changed();
    reply(index ? "GET" : "POST", "pending");
    assert.match(p.data.homeworkNote, index ? /^正在检查你说的答案/ : /^正在检查题图/);
    t.mock.timers.tick(3000);
    reply("GET", "ready");
    assert.equal(p.data.homeworkNote, note);
  }
  t.mock.timers.tick(6000);
  assert.equal(requests.length, 0);
});

const uploadPath = process.env.XIAOMAN_TABLET_UPLOAD;
if (uploadPath) test("Go tablet homework upload", async t => {
  assert.ok(useDist);
  const { origin, photos } = JSON.parse(readFileSync(uploadPath, "utf8"));
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  assert.equal(photos.length, 2);
  const { p, capture, connectReady, removed, reads, state } = homeworkPage(t);
  let live: WebSocket, sessionID: string, first: any, firstHeaders: Record<string, string>;
  const send = async (method: string, headers: Record<string, string>, data?: ArrayBuffer) => {
    // Change only the destination. node:http never follows redirects.
    const response = await new Promise<IncomingMessage>((resolve, reject) => {
      const outgoing = request(origin + "/api/tablet/homework", { method, headers, agent: false }, resolve);
      outgoing.on("error", reject);
      outgoing.end(data && Buffer.from(data));
    });
    let body = "";
    for await (const chunk of response.setEncoding("utf8")) body += chunk;
    return { status: response.statusCode, body };
  };
  const forward = async (method: string) => {
    assert.deepEqual(requests.map(r => [r.method, r.url]), [[method, homeworkUrl]]);
    const req = requests[0];
    assert.ok(req.header["X-Session-ID"] === sessionID, "page used the wrong tablet session");
    if (method === "POST") assert.ok(req.data instanceof ArrayBuffer);
    else assert.equal(req.data, undefined);
    const { status, body } = await send(req.method, req.header, req.data);
    assert.equal(status, 200);
    const panel = JSON.parse(body);
    respond(panel);
    assert.equal(requests.length, 0);
    return panel;
  };
  for (const [index, note] of [
    "再检查一下（照片上的答案）\n想想总数",
    "做对了（照片上的答案）\n结果正确",
  ].entries()) {
    if (index) {
      p.retakeHomework();
      listeners.Stop({});
    } else p.takeHomework();
    state.input = jpeg();
    await capture();
    const preview = "wxfile://preview" + (index + 1) + ".jpg";
    assert.equal(p.data.homeworkPhoto, preview);
    if (index) {
      assert.ok(socket.done, "camera trip did not close the first call");
      live.close();
    }
    const ws = live = new WebSocket(origin.replace(/^http:/, "ws:") + "/tablet/live");
    t.after(() => ws.close());
    const data = await new Promise<string>((resolve, reject) => {
      ws.onmessage = event => resolve(event.data);
      ws.onerror = ws.onclose = () => reject(Error("tablet WebSocket closed before ready"));
    });
    const ready = JSON.parse(data);
    assert.equal(ready.type, "ready");
    assert.equal(ready.homework, true);
    assert.match(ready.session_id, /^[0-9a-f]{32}$/);
    assert.ok(ready.session_id !== sessionID, "tablet reused a session");
    sessionID = ready.session_id;
    connectReady(data);
    if (!index) firstHeaders = { ...requests[0].header };
    const current = await forward("GET");
    if (index) {
      assert.deepEqual(current, first);
      assert.equal((await send("GET", firstHeaders)).status, 403);
      assert.equal((await send("DELETE", { ...firstHeaders, "X-Homework-Base": first.ref })).status, 403);
      p.refreshHomework();
      assert.deepEqual(await forward("GET"), first);
      assert.equal(p.data.homeworkPhoto, preview);
    }
    assert.equal(p.data.homeworkStatus, index ? "ready" : "empty");
    assert.equal(p.data.homeworkCheck, index ? "再检查" : "检查");
    // Supply only the exported file. The built page creates the actual POST.
    state.input = Uint8Array.from(Buffer.from(photos[index], "base64")).buffer;
    await p.checkHomework();
    assert.equal(reads.at(-1), preview);
    if (index) assert.ok(requests[0].header["X-Homework-Base"] === first.ref);
    let panel = await forward("POST");
    while (p.data.homeworkStatus === "pending") {
      assert.match(p.data.homeworkNote, /^正在检查题图/);
      t.mock.timers.tick(3000);
      panel = await forward("GET");
    }
    if (!index) {
      first = panel;
      assert.equal(first.version, 1);
      assert.ok(first.ref && first.photo_id);
    }
    assert.equal(p.data.homeworkStatus, "ready");
    assert.equal(p.data.homeworkNote, note);
    assert.equal(p.data.homeworkPhoto, preview);
    assert.ok(!removed.includes(preview));
  }
  p.clearHomework();
  assert.equal(requests.length, 0);
  assert.equal(modal.confirmText, "清除");
  modal.success({ confirm: true });
  await forward("DELETE");
  assert.equal(p.data.homeworkStatus, "empty");
  assert.equal(p.data.homeworkPhoto, "");
  assert.ok(removed.includes("wxfile://preview2.jpg"));
  t.mock.timers.tick(6000);
  assert.equal(requests.length, 0);
});

for (const stage of ["refresh", "retake", "upload"]) {
  test("invalidated homework reply never displays an obsolete result during " + stage, async t => {
    const { p, connect, capture } = homeworkPage(t);
    if (stage === "upload") {
      p.takeHomework();
      await capture();
    }
    connect();
    respond(stage === "upload" ? empty : task);
    if (stage === "upload") await p.checkHomework();
    else p.refreshHomework();
    const photo = p.data.homeworkPhoto;
    const base = stage === "upload" ? uploaded(requests[0]) : task;
    const updates: any[] = [];
    const set = p.setData.bind(p);
    p.setData = (fields: any, done?: () => void) => {
      if ("homeworkNote" in fields) updates.push({ ...fields });
      return set(fields, done);
    };
    changed();
    changed();
    respond(stage === "retake"
      ? { ...base, status: "retake", verdict: "insufficient", clarification: "请拍清右侧" }
      : { ...base, status: "ready", verdict: "correct", hint: "验算一下" });
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    assert.ok(updates.length > 0);
    for (const update of updates) {
      assert.doesNotMatch(update.homeworkNote, /做对了|验算一下|请拍清右侧/);
      assert.equal(update.homeworkBusy, true);
    }
    if (stage === "retake") {
      respond({}, 503);
      assert.match(p.data.homeworkNote, /没查到最新进度/);
    } else {
      respond({ ...base, status: "ready", ref: "oral", version: 2,
        answer_source: "oral", verdict: "incorrect", hint: "检查个位" });
      assert.match(p.data.homeworkNote, /再检查一下（你说的答案）\n检查个位/);
      assert.equal(p.data.homeworkPhoto, photo);
    }
    assert.equal(p.data.homeworkBusy, false);
    t.mock.timers.tick(3000);
    assert.equal(requests.length, 0);
  });
}

test("real homework controls are distinct from the offline camera and require the child view", () => {
  const root = new URL(useDist ? "../dist/" : "../src/", import.meta.url);
  const ui = readFileSync(new URL("pages/study/study.wxml", root), "utf8");
  const [panel, local] = ui.split("平板自检");
  assert.match(panel, /bound && !parent/);
  assert.match(panel, /镜头正对纸面.*一道题.*避开姓名和人脸/);
  assert.match(panel, /<image [^>]*src="{{homeworkPhoto}}"[^>]*bindload="homeworkLoaded"[^>]*data-path="{{homeworkPhoto}}"/);
  for (const name of ["take", "retake", "check", "cancel", "clear", "refresh"])
    assert.ok(panel.includes('bindtap="' + name + 'Homework"'), name);
  assert.match(panel, /wx:if="{{homeworkRetry}}"[^>]*bindtap="retryHomework"[^>]*>重拍<\/button>/);
  assert.match(local, /bindtap="takePhoto"/);
  assert.doesNotMatch(local, /checkHomework/);
});

test("clear confirmation keeps the preview on cancel and resumes pending checks", async t => {
  const { p, connect, capture, removed } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  await p.checkHomework();
  const pending = uploaded(requests[0]);
  respond(pending);
  const photo = p.data.homeworkPhoto;
  p.clearHomework();
  assert.equal(requests.length, 0);
  assert.match(modal.content, /云端.*题图.*检查结果.*追问/);
  assert.equal(modal.cancelText, "保留");
  assert.equal(modal.confirmText, "清除");
  assert.ok(p.data.homeworkBusy);
  const first = modal;
  p.clearHomework();
  assert.ok(modal === first, "a second tap must not replace the open dialog");
  t.mock.timers.tick(4000);
  assert.equal(requests.length, 0);
  first.success({ cancel: true });
  assert.equal(p.data.homeworkBusy, false);
  assert.equal(p.data.homeworkPhoto, photo);
  assert.ok(!removed.includes(photo));
  t.mock.timers.tick(4000);
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond({ ...result, ...pending, status: "ready" });
  p.clearHomework();
  first.success({ confirm: true });
  assert.equal(requests.length, 0);
  modal.success({ confirm: true });
  modal.success({ confirm: true });
  assert.deepEqual(requests.map(r => r.method), ["DELETE"]);
  assert.equal(requests[0].header["X-Homework-Base"], pending.ref);
  respond(empty);
  assert.ok(removed.includes(photo));
});

test("clear confirmation never applies to a spoken revision or cancellation", t => {
  const { p, connect } = homeworkPage(t);
  connect();
  respond(result);
  for (const next of [
    { ...result, ref: "updated", version: 2, answer_source: "oral" },
    { ...task, ref: "updated", version: 2, status: "canceled" },
  ]) {
    p.clearHomework();
    assert.equal(requests.length, 0);
    changed();
    changed();
    modal.success({ confirm: true });
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    assert.match(p.data.homeworkNote, /未清除/);
    respond(next);
    assert.equal(requests.length, 0);
    assert.equal(p.data.homeworkStatus, next.status);
  }
  p.clearHomework();
  modal.success({ confirm: true });
  assert.equal(requests[0].method, "DELETE");
  assert.equal(requests[0].header["X-Homework-Base"], "updated");
  respond(empty);
});

test("clear confirmation expires on reconnect even with the same worksheet", t => {
  const { p, connect } = homeworkPage(t);
  connect();
  respond(result);
  p.clearHomework();
  assert.equal(requests.length, 0);
  const old = modal;
  p.endCall();
  listeners.Stop({});
  connect(true, "e".repeat(32));
  respond(result);
  old.success({ confirm: true });
  assert.equal(requests.length, 0);
  assert.equal(p.data.homeworkStatus, "ready");
  p.clearHomework();
  storage = { ...storage, credential: "1".repeat(64) };
  modal.success({ confirm: true });
  assert.equal(requests.length, 0);
  assert.equal(p.data.calling, false);
});

test("clear confirmation needs an explicit yes and can recover from dialog errors", t => {
  const { p, connect } = homeworkPage(t);
  connect();
  respond(result);
  for (const reply of [{}, { confirm: "true" }, { confirm: false }]) {
    p.clearHomework();
    assert.equal(requests.length, 0);
    modal.success(reply);
    assert.equal(p.data.homeworkBusy, false);
  }
  p.clearHomework();
  modal.fail();
  assert.match(p.data.homeworkNote, /未清除/);
  t.mock.method(platform, "showModal", () => { throw Error("dialog unavailable"); });
  p.clearHomework();
  assert.match(p.data.homeworkNote, /未清除/);
  assert.equal(p.data.homeworkBusy, false);
  assert.equal(p.data.homeworkStatus, "ready");
  assert.equal(requests.length, 0);
});

test("homework preview must load before the child can submit the photo", async t => {
  const { p, capture, connect, reads } = homeworkPage(t);
  p.takeHomework();
  await capture(false);
  connect();
  respond(empty);
  const path = p.data.homeworkPhoto;
  assert.ok(path);
  await p.checkHomework();
  assert.equal(requests.length, 0, "no upload before the preview loads");
  assert.ok(!reads.includes(path), "do not even prepare the upload");
  assert.equal(p.data.homeworkCheck, "");
  assert.match(p.data.homeworkNote, /正在加载/);
  assert.ok(p.data.homeworkRetry);
  previewLoaded(p, path);
  assert.equal(p.data.homeworkCheck, "检查");
  assert.equal(requests.length, 0);
  await p.checkHomework();
  assert.equal(reads.at(-1), path);
  assert.deepEqual(requests.map(r => r.method), ["POST"]);
});

test("homework preview retry ignores the previous image load and waits for the new one", async t => {
  const { p, capture, connect } = await revisionDraft(t);
  const old = p.data.homeworkPhoto;
  p.retryHomework();
  listeners.Stop({});
  await capture(false);
  connect();
  respond(result);
  assert.equal(p.data.homeworkCheck, "");
  previewLoaded(p, old);
  await p.checkHomework();
  assert.equal(requests.length, 0);
  changed();
  respond(spokenUpdate);
  assert.equal(p.data.homeworkCheck, "");
  previewLoaded(p, p.data.homeworkPhoto);
  assert.equal(p.data.homeworkCheck, "再检查");
  assert.match(p.data.homeworkNote, /原题已更新/);
  assert.equal(requests.length, 0);
  await p.checkHomework();
  assert.equal(requests[0].header["X-Homework-Base"], spokenUpdate.ref);
});

test("homework preview load from a changed binding cannot unlock a photo", async t => {
  const { p, capture, connect } = homeworkPage(t);
  p.takeHomework();
  await capture(false);
  connect();
  respond(empty);
  storage = { device_id: id, credential: token };
  previewLoaded(p, p.data.homeworkPhoto);
  assert.equal(p.data.homeworkCheck, "");
  await p.checkHomework();
  assert.equal(requests.length, 0);
  assert.equal(p.data.homeworkPhoto, "");
  assert.equal(p.data.calling, false);
});

test("homework preview loading twice cannot replace the upload status", async t => {
  const { p, capture, connect } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  await p.checkHomework();
  const path = p.data.homeworkPhoto;
  previewLoaded(p, path);
  assert.match(p.data.homeworkNote, /正在提交/);
  const receipt = uploaded(requests[0]);
  respond({ ...result, ...receipt, status: "ready" });
  previewLoaded(p, path);
  assert.match(p.data.homeworkNote, /验算/);
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(requests.length, 0);
});

for (const stage of ["posting", "pending", "refresh", "ready", "oral", "retake", "unknown"]) {
  test("late homework preview error preserves " + stage, async t => {
    const { p, capture, connect, removed } = homeworkPage(t);
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    const path = p.data.homeworkPhoto;
    await p.checkHomework();
    assert.equal(requests[0].method, "POST");
    const sent = uploaded(requests[0]);
    const ready = { ...result, ...sent, status: "ready" };
    if (stage !== "posting") respond(sent);
    if (stage !== "posting" && stage !== "pending") {
      changed();
      if (stage === "retake") respond({ ...sent, status: "retake", verdict: "insufficient", clarification: "请拍清右侧" });
      if (stage === "unknown") respond({ ...sent, status: "unknown" });
      if (stage === "ready" || stage === "oral") respond(ready);
      if (stage === "oral") {
        changed();
        respond({ ...ready, version: 2, ref: "oral", answer_source: "oral", verdict: "incorrect", hint: "检查个位" });
      }
    }
    const expected = {
      posting: /正在提交/, pending: /正在检查/, refresh: /正在查询/, ready: /做对了.*照片/,
      oral: /再检查一下.*你说的答案/, retake: /请拍清右侧/, unknown: /未知.*没有自动重试/,
    };
    const note = p.data.homeworkNote;
    assert.match(note, expected[stage]);
    p.homeworkError({ currentTarget: { dataset: { path } } });
    previewLoaded(p, path);
    assert.equal(p.data.homeworkNote, note, "a local preview error replaced the check status");
    assert.equal(p.data.homeworkPhoto, "");
    assert.ok(removed.includes(path));
    assert.equal(p.data.homeworkCheck, "");
    assert.equal(p.data.homeworkDraft, false);
    await p.checkHomework();
    if (stage === "pending") t.mock.timers.tick(3000);
    if (stage === "posting" || stage === "pending" || stage === "refresh") {
      assert.equal(p.data.homeworkBusy, true);
      assert.deepEqual(requests.map(r => r.method), [stage === "posting" ? "POST" : "GET"]);
      respond(ready);
      assert.match(p.data.homeworkNote, /验算一下/);
    }
    assert.equal(p.data.homeworkPhoto, "");
    assert.equal(p.data.homeworkCurrent, true);
    t.mock.timers.tick(6000);
    assert.equal(requests.length, 0);
  });
}

test("homework preview failure cannot be undone by a late load", async t => {
  const { p, capture, connect, removed } = homeworkPage(t);
  p.takeHomework();
  await capture(false);
  connect();
  respond(empty);
  const path = p.data.homeworkPhoto;
  p.homeworkError({ currentTarget: { dataset: { path } } });
  previewLoaded(p, path);
  assert.ok(removed.includes(path));
  assert.match(p.data.homeworkNote, /无法预览/);
  assert.equal(p.data.homeworkCheck, "");
  await p.checkHomework();
  assert.equal(requests.length, 0);
});

test("homework preview loading during a refresh cannot enable a stale draft", async t => {
  const { p, capture, connect } = homeworkPage(t);
  p.takeHomework();
  await capture(false);
  connect();
  respond(empty);
  changed();
  previewLoaded(p, p.data.homeworkPhoto);
  assert.match(p.data.homeworkNote, /正在查询/);
  respond(result);
  assert.equal(p.data.homeworkCheck, "");
  await p.checkHomework();
  assert.equal(requests.length, 0);
});

test("self-test pictures cannot be sent, even in an enabled call", async (t) => {
  const { p, capture, connect, reads } = homeworkPage(t);
  p.takePhoto();
  await capture();
  assert.ok(p.data.photo);
  connect();
  respond(empty);
  await p.checkHomework();
  assert.equal(requests.length, 0);
  assert.equal(reads.length, 1);
});

test("only a child and strict voice capability can check, never before successful GET", async (t) => {
  const { p, shots, connect, capture } = homeworkPage(t);
  storage = undefined;
  p.takeHomework();
  storage = { device_id: id, credential: key };
  p.api.cookie = "management_family=test";
  p.takeHomework();
  p.api.clear();
  assert.equal(shots.length, 0);
  for (const [flag, sid] of [["true", session], [false, session], [true, "bad"]]) {
    p.takeHomework();
    await capture();
    connect(flag, sid);
    if (p.data.calling) changed();
    await p.checkHomework();
    assert.equal(requests.length, 0);
    p.endCall();
    listeners.Stop?.({});
    assert.equal(p.data.homeworkPhoto, "");
  }
  p.takeHomework();
  await capture();
  connect();
  await p.checkHomework();
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond(empty, 503);
  assert.match(p.data.homeworkNote, /先刷新.*再问作业/);
  await p.checkHomework();
  assert.equal(requests.length, 0);
});

test("retry the preview before calling, upload only the new upright image after checking", async (t) => {
  const { p, capture, connect, shots, removed, state, exports, reads } = homeworkPage(t);
  p.retryHomework();
  assert.equal(shots.length, 0);
  p.takeHomework();
  await capture();
  const first = p.data.homeworkPhoto;
  assert.ok(p.data.homeworkRetry);
  p.retryHomework();
  p.retryHomework();
  assert.equal(shots.length, 1);
  assert.ok(removed.includes(first));
  state.input = jpeg(4000, 3000, 6);
  await capture();
  const next = p.data.homeworkPhoto;
  assert.equal(next, "wxfile://preview2.jpg");
  assert.deepEqual(exports[1].canvas.drawing.matrix, [0, 1, -1, 0, 1920, 0]);
  p.homeworkError({ currentTarget: { dataset: { path: first } } });
  assert.equal(p.data.homeworkPhoto, next);
  assert.equal(requests.length, 0);
  connect();
  p.retryHomework();
  assert.equal(shots.length, 0);
  respond(empty);
  assert.equal(p.data.homeworkCheck, "检查");
  assert.equal(requests.length, 0);
  await p.checkHomework();
  assert.equal(requests.length, 1);
  assert.equal(requests[0].method, "POST");
  assert.equal(reads.at(-1), next);
});

test("conflicting EXIF orientation asks for a retake before homework upload", async t => {
  const { p, capture, state, removed, exports, connect } = homeworkPage(t);
  state.input = jpegWithExif([[6], [8]]);
  p.takeHomework();
  await capture();
  assert.match(p.data.homeworkNote, /方向.*重拍/);
  assert.ok(removed.includes("wxfile://camera.jpg"));
  assert.equal(exports.length, 0);
  connect();
  respond(empty);
  await p.checkHomework();
  assert.equal(requests.length, 0, "conflicting photo uploaded after connection");
  assert.equal(p.data.homeworkPhoto, "");
  assert.equal(p.data.homeworkDraft, false);
  assert.equal(p.data.homeworkCheck, "");

  state.input = jpegWithExif([[6], []]);
  p.takeHomework();
  listeners.Stop({});
  await capture();
  assert.deepEqual(exports[0].canvas.drawing.matrix, [0, 1, -1, 0, 1920, 0]);
  connect();
  respond(empty);
  assert.equal(p.data.homeworkCheck, "检查");
  assert.equal(requests.length, 0);
  await p.checkHomework();
  assert.deepEqual(requests.map(r => r.method), ["POST"]);
});

test("retry a revision preview across calls without turning it into another task", async (t) => {
  const { p, capture, connect, removed } = homeworkPage(t);
  connect();
  respond(result);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(result);
  const first = p.data.homeworkPhoto;
  p.retryHomework();
  assert.ok(socket.done);
  listeners.Stop({});
  assert.ok(removed.includes(first));
  await capture();
  assert.equal(requests.length, 0);
  connect();
  respond(result);
  assert.equal(p.data.homeworkCheck, "再检查");
  assert.equal(requests.length, 0);
  await p.checkHomework();
  assert.equal(requests[0].header["X-Homework-Base"], result.ref);
  assert.equal(uploaded(requests[0]).task_id, result.task_id);
});

test("retry keeps the original revision pinned even before reconnecting", async (t) => {
  const { p, capture, connect, shots } = homeworkPage(t);
  connect();
  respond(result);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  p.retryHomework();
  await capture();
  connect();
  respond({ ...result, ref: "changed", version: 2 });
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(p.data.homeworkRetry, false);
  p.retryHomework();
  assert.equal(shots.length, 0);
  assert.equal(p.data.calling, true);
  await p.checkHomework();
  assert.equal(requests.length, 0);
});

test("canceling a preview retry discards the old draft and any late camera result", async (t) => {
  const { p, capture, shots, removed } = homeworkPage(t);
  p.takeHomework();
  await capture();
  const first = p.data.homeworkPhoto;
  p.retryHomework();
  p.cancelCapture();
  const late = "wxfile://late.jpg";
  await shots.shift().success({ type: "image", tempFiles: [{ tempFilePath: late }] });
  assert.ok(removed.includes(first) && removed.includes(late));
  assert.equal(p.data.homeworkPhoto, "");
  assert.equal(p.data.homeworkDraft, false);
  assert.equal(requests.length, 0);
});

test("confirm just the rotated draft once, poll pending, show oral provenance, change or revise then clear", async (t) => {
  const { p, capture, connect, reads, removed, state } = homeworkPage(t);
  p.takeHomework();
  await capture();
  assert.equal(p.data.homeworkPhoto, "wxfile://preview1.jpg");
  assert.equal(p.data.homeworkDraft, true);
  assert.equal(requests.length, 0);
  connect();
  const read = requests[0];
  assert.equal(read.url, homeworkUrl);
  assert.equal(read.method, "GET");
  assert.equal(read.data, undefined);
  assert.equal(read.enableCache, false);
  respond(empty);
  assert.equal(requests.length, 0);
  state.input = jpeg(640, 480, 0);
  const wait = p.checkHomework();
  p.checkHomework();
  await wait;
  assert.equal(requests.length, 1);
  const upload = requests[0];
  assert.equal(upload.url, homeworkUrl);
  assert.equal(upload.method, "POST");
  assert.equal(upload.header["Content-Type"], "image/jpeg");
  assert.equal(upload.header["X-Homework-Base"], undefined);
  assert.deepEqual(upload.data, state.input);
  assert.equal(reads.at(-1), p.data.homeworkPhoto);
  for (const req of [read, upload]) {
    assert.equal(req.header.Authorization, "Bearer " + key);
    assert.equal(req.header["X-Session-ID"], session);
    assert.equal(req.header.Cookie, undefined);
  }
  const first = uploaded(upload);
  for (const uuid of [first.task_id, first.request_id])
    assert.match(uuid, /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/);
  assert.notEqual(first.task_id, first.request_id);
  respond(first);
  assert.ok(p.data.homeworkPhoto);
  assert.equal(p.data.homeworkDraft, false);
  await p.checkHomework();
  t.mock.timers.tick(1000);
  assert.equal(requests.length, 0);
  t.mock.timers.tick(4000);
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond({ ...result, task_id: first.task_id, request_id: first.request_id });
  assert.match(p.data.homeworkNote, /照片.*答案/);
  assert.match(p.data.homeworkNote, /验算一下/);
  t.mock.timers.tick(20000);
  assert.equal(requests.length, 0);
  changed();
  const oral = { ...result, task_id: first.task_id, answer_source: "oral", ref: "oral_ref", version: 2 };
  respond(oral);
  assert.match(p.data.homeworkNote, /说的答案/);
  changed();
  respond({ ...oral, oral_condition: true });
  assert.match(p.data.homeworkNote, /说的条件和答案/);
  assert.ok(p.data.homeworkPhoto);
  for (const secret of [key, token, session, first.task_id, oral.ref, first.photo_id]) assert.ok(!JSON.stringify(p.data).includes(secret));

  state.input = jpeg();
  p.retakeHomework();
  assert.ok(socket.done);
  listeners.Stop({});
  await capture();
  assert.equal(requests.length, 0);
  assert.equal(p.data.calling, false);
  connect();
  respond(oral);
  assert.doesNotMatch(p.data.homeworkNote, /验算一下|做对/);
  await p.checkHomework();
  const revised = { ...uploaded(requests[0]), version: 3, ref: "revision" };
  assert.equal(revised.task_id, first.task_id);
  assert.notEqual(revised.request_id, first.request_id);
  assert.equal(requests[0].header["X-Homework-Base"], oral.ref);
  respond(revised);
  p.cancelHomework();
  const cancel = requests[0];
  assert.equal(cancel.url, homeworkUrl + "/cancel");
  assert.equal(cancel.method, "POST");
  assert.equal(cancel.data, undefined);
  assert.equal(cancel.header["X-Homework-Base"], revised.ref);
  const canceled = { ...revised, status: "canceled" };
  respond(canceled);
  assert.equal(p.data.homeworkStatus, "canceled");
  p.takeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(canceled);
  await p.checkHomework();
  const next = { ...uploaded(requests[0]), ref: "new", version: 4 };
  assert.notEqual(next.task_id, revised.task_id);
  assert.equal(requests[0].header["X-Homework-Base"], "canceled_" + revised.ref);
  respond(next);
  p.clearHomework();
  modal.success({ confirm: true });
  assert.equal(requests[0].method, "DELETE");
  assert.equal(requests[0].data, undefined);
  assert.equal(requests[0].header["X-Homework-Base"], next.ref);
  respond(empty);
  assert.equal(p.data.homeworkPhoto, "");
  assert.ok(removed.includes("wxfile://preview3.jpg"));
  t.mock.timers.tick(6000);
  assert.equal(requests.length, 0);
});

test("a changed base blocks stale revision, and voice changes during GET require one fresh read", async (t) => {
  const { p, connect, capture } = homeworkPage(t);
  connect();
  changed();
  changed();
  const first = requests[0];
  respond(task);
  first.success({ statusCode: 401 });
  assert.equal(p.data.calling, true);
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond({ ...task, status: "retake", verdict: "insufficient", clarification: "请补拍右侧" });
  assert.match(p.data.homeworkNote, /请补拍右侧/);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond({ ...result, ref: "changed" });
  await p.checkHomework();
  assert.doesNotMatch(p.data.homeworkNote, /验算/);
  assert.equal(requests.length, 0);
});

async function revisionDraft(t: any) {
  const page = homeworkPage(t);
  const { p, connect, capture } = page;
  connect();
  respond(result);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(result);
  assert.equal(p.data.homeworkCheck, "再检查");
  return page;
}

const spokenUpdate = { ...result, version: 2, ref: "voice_version", answer_source: "oral" };

const missingOriginal = { ...task, status: "failed", photo_id: undefined };
for (const [stage, next] of [
  ["camera", { ...result, photo_id: "d".repeat(32) }],
  ["retry", { ...result, photo_id: "e".repeat(32) }],
  ["refresh", { ...result, photo_id: undefined }],
  ["invalid marker", { ...task, status: "failed", photo_id: "bad" }],
  ["missing to malformed", { ...missingOriginal, photo_id: "bad" }],
  ["missing to null", { ...missingOriginal, photo_id: null }],
  ["missing to ready", { ...result, photo_id: undefined }],
  ["after loss", { ...result, photo_id: "d".repeat(32) }],
  ["task", { ...result, task_id: task.request_id }],
  ["version", { ...result, version: 2 }],
  ["request", { ...result, request_id: task.task_id }],
  ["missing to different request", { ...missingOriginal, request_id: task.task_id }],
  ["after oral update", { ...spokenUpdate, photo_id: "d".repeat(32) }],
] as const) {
  test("revision draft rejects inconsistent identity at the same ref: " + stage, async t => {
    const { p, capture, connect, shots, reads } = homeworkPage(t);
    connect();
    const fromMissing = stage.startsWith("missing to ");
    respond(fromMissing ? missingOriginal : result);
    p.retakeHomework();
    listeners.Stop({});
    await capture();
    if (stage === "retry") {
      p.retryHomework();
      await capture();
    }
    connect();
    if (!fromMissing && stage !== "camera" && stage !== "retry") {
      respond(result);
      if (stage === "after loss") {
        changed();
        respond(missingOriginal);
        assert.equal(p.data.homeworkCheck, "再检查");
      }
      if (stage === "after oral update") {
        changed();
        respond(spokenUpdate);
        assert.equal(p.data.homeworkCheck, "再检查");
      }
      changed();
    }
    const photo = p.data.homeworkPhoto;
    respond(next);
    await p.checkHomework();
    assert.equal(requests.length, 0, "old draft must not upload");
    assert.ok(!reads.includes(photo));
    assert.equal(p.data.homeworkCheck, "");
    assert.equal(p.data.homeworkRetry, false);
    assert.match(p.data.homeworkNote, /重拍|重新拍题/);
    p.retryHomework();
    assert.equal(shots.length, 0);
    for (const key of [task.task_id, task.photo_id, next.ref]) assert.ok(!JSON.stringify(p.data).includes(key));
    if (stage !== "after loss") return;
    changed();
    respond({ ...spokenUpdate, photo_id: "d".repeat(32) });
    await p.checkHomework();
    assert.equal(requests.length, 0, "a conflicting marker must not become the new base");
    assert.equal(p.data.homeworkCheck, "");
    p.removeHomework();
    p.refreshHomework();
    respond(missingOriginal);
    p.retakeHomework();
    listeners.Stop({});
    await capture();
    connect();
    respond(missingOriginal);
    assert.equal(p.data.homeworkCheck, "再检查");
    assert.equal(requests.length, 0);
    await p.checkHomework();
    assert.equal(requests.length, 1);
    assert.equal(requests[0].method, "POST");
    assert.equal(requests[0].header["X-Homework-Base"], task.ref);
    assert.equal(requests[0].header["X-Homework-Task"], task.task_id);
    assert.notEqual(reads.at(-1), photo);
  });
}

for (const restored of [false, true]) {
  test("revision draft needs the original marker before following speech after loss: " + restored, async t => {
    const { p } = await revisionDraft(t);
    changed();
    respond(missingOriginal);
    assert.equal(p.data.homeworkCheck, "再检查");
    if (restored) {
      changed();
      respond(result);
    }
    changed();
    respond(spokenUpdate);
    assert.equal(requests.length, 0);
    assert.equal(p.data.homeworkCheck, restored ? "再检查" : "");
    await p.checkHomework();
    assert.equal(requests.length, restored ? 1 : 0);
    if (restored) assert.equal(requests[0].header["X-Homework-Base"], spokenUpdate.ref);
  });
}

test("revision draft follows a new oral request but rejects a later mismatch at that ref", async t => {
  const { p, reads } = await revisionDraft(t);
  const photo = p.data.homeworkPhoto;
  const oral = { ...spokenUpdate, request_id: "eeeeeeee-eeee-4000-8000-000000000000" };
  for (const status of ["pending", "ready"]) {
    changed();
    respond({ ...oral, status });
    assert.equal(p.data.homeworkCheck, "再检查");
    assert.equal(requests.length, 0);
    assert.ok(!JSON.stringify(p.data).includes(oral.request_id));
  }
  changed();
  respond(spokenUpdate);
  assert.equal(p.data.homeworkCheck, "", "old request on the new ref cannot confirm a draft");
  changed();
  respond({ ...oral, version: 3, ref: "another_revision" });
  await p.checkHomework();
  assert.equal(requests.length, 0);
  assert.equal(p.data.homeworkRetry, false);
  assert.ok(!reads.includes(photo));
});

for (const event of ["before click", "conflict", "conflict with notification", "failed refresh"]) {
  test("revision draft after spoken update: " + event, async t => {
    const { p, reads, removed } = await revisionDraft(t);
    const photo = p.data.homeworkPhoto;
    let request;
    if (event === "before click") changed();
    else {
      await p.checkHomework();
      request = uploaded(requests[0]).request_id;
      if (event === "conflict with notification") changed();
      respond({}, 409);
    }
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    await p.checkHomework();
    assert.equal(requests.length, 1);
    if (event === "failed refresh") {
      requests.shift().fail();
      assert.equal(p.data.homeworkCheck, "");
      assert.equal(p.data.homeworkRetry, false);
      p.retryHomework();
      assert.equal(p.data.calling, true);
      await p.checkHomework();
      assert.equal(requests.length, 0);
      p.refreshHomework();
    }
    respond(spokenUpdate);
    assert.equal(p.data.homeworkPhoto, photo);
    assert.ok(!removed.includes(photo));
    assert.equal(p.data.homeworkCheck, "再检查");
    assert.match(p.data.homeworkNote, /更新.*新照片.*再检查/);
    assert.equal(p.data.homeworkBusy, false);
    assert.ok(!JSON.stringify(p.data).includes(spokenUpdate.ref));
    assert.doesNotMatch(p.data.homeworkNote, /做对|验算/);
    assert.equal(requests.length, 0);
    changed();
    respond({ ...spokenUpdate, version: 3, ref: "supplement", oral_condition: true });
    assert.equal(requests.length, 0);
    await p.checkHomework();
    assert.equal(requests.length, 1);
    assert.equal(requests[0].method, "POST");
    assert.equal(requests[0].header["X-Homework-Base"], "supplement");
    assert.equal(uploaded(requests[0]).task_id, result.task_id);
    assert.notEqual(uploaded(requests[0]).request_id, request);
    assert.equal(reads.at(-1), photo);
  });
}

for (const [reason, next] of Object.entries({
  cleared: empty, canceled: { ...spokenUpdate, status: "canceled" },
  "same ref": result, "reused ref": { ...spokenUpdate, ref: result.ref }, "same version": { ...spokenUpdate, version: 1 },
  "different question": { ...spokenUpdate, task_id: task.request_id },
  "different photo": { ...spokenUpdate, photo_id: "d".repeat(32) },
  "missing photo": { ...spokenUpdate, photo_id: undefined },
})) {
  test("revision draft conflict stays blocked: " + reason, async t => {
    const { p, shots } = await revisionDraft(t);
    await p.checkHomework();
    respond({}, 409);
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    respond(next);
    assert.equal(p.data.homeworkCheck, "");
    assert.equal(p.data.homeworkRetry, false);
    p.retryHomework();
    await p.checkHomework();
    assert.equal(shots.length, 0);
    assert.equal(requests.length, 0);
  });
}

for (const next of [result, spokenUpdate]) {
  test("revision draft survives failed voice lookup then manual refresh " + next.version, async t => {
    const { p } = await revisionDraft(t);
    const photo = p.data.homeworkPhoto;
    changed();
    requests.shift().fail();
    assert.equal(p.data.homeworkCheck, "");
    await p.checkHomework();
    assert.equal(requests.length, 0);
    p.refreshHomework();
    respond(next);
    assert.equal(p.data.homeworkPhoto, photo);
    assert.equal(p.data.homeworkCheck, "再检查");
    assert.equal(requests.length, 0);
    await p.checkHomework();
    assert.equal(requests[0].header["X-Homework-Base"], next.ref);
  });
}

test("revision draft cannot cross a different first read or later attach to that voice update", async t => {
  const { p, connect, capture } = homeworkPage(t);
  connect();
  respond(result);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(spokenUpdate);
  changed();
  respond({ ...spokenUpdate, version: 3, ref: "again" });
  await p.checkHomework();
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(requests.length, 0);
});

test("a new question is not a revision draft even when a newer voice result uses the same image", async t => {
  const { p, connect, capture } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(result);
  changed();
  respond(spokenUpdate);
  await p.checkHomework();
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(requests.length, 0);
});

test("revision draft cannot follow an update without verified photo markers", async t => {
  const { p, capture, connect } = homeworkPage(t);
  const noMarker = { ...result, photo_id: undefined };
  connect();
  respond(noMarker);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(noMarker);
  changed();
  respond({ ...spokenUpdate, photo_id: undefined });
  await p.checkHomework();
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(requests.length, 0);
});

test("revision draft never survives an uncertain write", async t => {
  const { p, removed } = await revisionDraft(t);
  const photo = p.data.homeworkPhoto;
  await p.checkHomework();
  requests.shift().fail();
  assert.ok(removed.includes(photo));
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(requests.length, 0);
});

test("a photo selected before seeing any status cannot acknowledge a later cancellation", async t => {
  const { p, connect, capture } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  const stopped = { ...task, status: "canceled" };
  respond(stopped);
  await p.checkHomework();
  assert.equal(requests.length, 0);
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(p.data.homeworkRetry, false);
  p.removeHomework();
  assert.equal(p.data.homeworkStatus, "canceled");
  p.takeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(stopped);
  await p.checkHomework();
  assert.equal(requests[0].header["X-Homework-Base"], "canceled_" + task.ref);
});

test("cancellation blocks a revision draft even with the same ref, a fresh retake still works", async t => {
  const { p, capture, connect } = await revisionDraft(t);
  changed();
  const stopped = { ...task, status: "canceled" };
  respond(stopped);
  assert.equal(p.data.homeworkCheck, "");
  await p.checkHomework();
  assert.equal(requests.length, 0);
  p.removeHomework();
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(stopped);
  await p.checkHomework();
  assert.equal(requests[0].header["X-Homework-Base"], "canceled_" + task.ref);
});

test("revision draft conflict drops late results after disconnect", async t => {
  const { p, removed } = await revisionDraft(t);
  const photo = p.data.homeworkPhoto;
  await p.checkHomework();
  respond({}, 409);
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  p.endCall();
  respond(spokenUpdate);
  assert.equal(p.data.homeworkStatus, "");
  assert.equal(p.data.homeworkNote, "");
  assert.ok(removed.includes(photo));
  assert.equal(p.data.homeworkPhoto, "");
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(requests.length, 0);
});

test("a failed, conflicted or mismatched write never reports success or silently resubmits", async (t) => {
  const { p, connect, capture } = homeworkPage(t);
  for (const mode of ["conflict", "lost", "wrong request", "wrong task"]) {
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    await p.checkHomework();
    const sent = uploaded(requests[0]);
    if (mode === "lost") requests.shift().fail();
    else if (mode === "conflict") respond({ ...result, ...sent, status: "ready" }, 409);
    else respond({ ...result, ...sent, status: "ready",
      [mode === "wrong request" ? "request_id" : "task_id"]: task.request_id });
    assert.doesNotMatch(p.data.homeworkNote, /验算|做对/);
    assert.equal(p.data.homeworkPhoto, "");
    assert.equal(p.data.homeworkDraft, false);
    await p.checkHomework();
    assert.equal(requests.length, 0, mode);
    p.refreshHomework();
    assert.equal(requests[0].method, "GET");
    respond(result);
    p.endCall();
    listeners.Stop({});
  }
});

for (const [status, verdict, field] of [["ready", "correct", "hint"], ["retake", "insufficient", "clarification"]]) {
  for (const stage of ["upload", "read"]) {
    test("graded receipt text: " + stage + " " + field, async t => {
      const { p, connect, capture } = homeworkPage(t);
      let base = task;
      if (stage === "upload") {
        p.takeHomework();
        await capture();
        connect();
        respond(empty);
        await p.checkHomework();
        base = uploaded(requests[0]);
      } else {
        connect();
        respond(result);
        p.refreshHomework();
      }
      for (const text of ["检查\uFFFD个位", " \u0000\n", "　\u200B\u2060", "检查\uD835", "\uDC65个位"]) {
        respond({ ...base, status, verdict, [field]: text });
        assert.equal(p.data.homeworkStatus, "", JSON.stringify(text));
        assert.doesNotMatch(p.data.homeworkNote, /做对了|需要补充信息|验算一下|检查|个位/);
        assert.match(p.data.homeworkNote, /刷新/);
        t.mock.timers.tick(5000);
        assert.equal(requests.length, 0, "no automatic retry");
        p.refreshHomework();
        assert.deepEqual(requests.map(r => r.method), ["GET"]);
      }
      const original = " 先看第一行\n𝑥² ≥ 3 × 4　";
      respond({ ...base, status, verdict, [field]: original });
      assert.equal(p.data.homeworkStatus, status);
      assert.ok(p.data.homeworkNote.endsWith("\n" + original));
    });
  }
}

for (const [mode, fields] of Object.entries({
  photo: { clarification: "请补拍右侧" },
  oral: { answer_source: "oral", clarification: "请确认数字" },
  retake: { status: "retake", verdict: "insufficient", clarification: "请补拍右侧" },
  upload: { clarification: "请补拍右侧" },
  "blank hint": { hint: " 　\n" },
  "blank question": { status: "retake", verdict: "insufficient", clarification: "\t　", hint: "" },
  "null question": { clarification: null },
  "null hint": { status: "retake", verdict: "insufficient", clarification: "请补拍右侧", hint: null },
})) {
  test("contradictory homework receipt cannot give a verdict or request a retake: " + mode, async t => {
    const { p, connect, capture } = homeworkPage(t);
    if (mode === "upload") {
      p.takeHomework();
      await capture();
    }
    connect();
    let base = task;
    if (mode === "upload") {
      respond(empty);
      await p.checkHomework();
      base = uploaded(requests[0]);
    } else {
      respond(result);
      changed();
    }
    respond({ ...result, ...base, status: "ready", ...fields });
    assert.equal(p.data.homeworkStatus, "", "refuse the conflicting reply");
    assert.doesNotMatch(p.data.homeworkNote, /做对了|验算一下|请补拍右侧/);
    assert.match(p.data.homeworkNote, /刷新/);
    assert.equal(p.data.homeworkPhoto, "");
    t.mock.timers.tick(6000);
    assert.equal(requests.length, 0);
    p.refreshHomework();
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    respond({ ...base, status: "ready", verdict: "incorrect", hint: "检查个位", clarification: "" });
    assert.match(p.data.homeworkNote, /再检查一下.*照片上的答案.*\n检查个位/);
    p.refreshHomework();
    respond({ ...base, status: "retake", verdict: "insufficient", clarification: "核对数字", hint: "" });
    assert.match(p.data.homeworkNote, /需要补充信息.*\n核对数字/);
    assert.equal(requests.length, 0);
  });
}

for (const [label, fields] of Object.entries({
  task: { task_id: task.task_id }, request: { request_id: task.request_id }, version: { version: 2 },
  photo: { photo_id: "e".repeat(32) }, malformed: { photo_id: "bad" }, null: { photo_id: null },
  uppercase: { photo_id: task.photo_id.toUpperCase() },
})) {
  test("cancel receipt must match the displayed check: " + label, async t => {
    const { p, connect, capture, removed } = homeworkPage(t);
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    await p.checkHomework();
    const sent = uploaded(requests[0]);
    respond(sent);
    const photo = p.data.homeworkPhoto;
    p.cancelHomework();
    assert.equal(requests[0].url, homeworkUrl + "/cancel");
    respond({ ...sent, status: "canceled", ...fields });
    assert.equal(p.data.homeworkStatus, "", "contradictory cancel must not succeed");
    assert.match(p.data.homeworkNote, /刷新/);
    assert.equal(p.data.homeworkCurrent, false);
    assert.equal(p.data.homeworkPhoto, "");
    assert.ok(removed.includes(photo));
    p.cancelHomework();
    t.mock.timers.tick(4000);
    assert.equal(requests.length, 0);
    p.refreshHomework();
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    respond(sent);
    assert.equal(p.data.homeworkStatus, "pending");
  });
}

for (const [label, fields] of Object.entries({
  request: { request_id: task.request_id }, version: { version: 2 },
})) {
  test("same ref preview rejects changed " + label, async t => {
    const { p, connect, capture, removed } = homeworkPage(t);
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    await p.checkHomework();
    const sent = uploaded(requests[0]);
    respond(sent);
    const photo = p.data.homeworkPhoto;
    changed();
    respond({ ...result, ...sent, status: "ready", ...fields });
    assert.equal(p.data.homeworkPhoto, "", "contradictory refresh kept the old preview");
    assert.ok(removed.includes(photo));
    assert.equal(requests.length, 0);
  });
}

test("cancel receipt cannot treat a malformed first marker as an omission", t => {
  const { p, connect } = homeworkPage(t);
  connect();
  respond({ ...task, photo_id: undefined });
  p.cancelHomework();
  respond({ ...task, status: "canceled", photo_id: null });
  assert.equal(p.data.homeworkStatus, "", "malformed first marker must not confirm cancellation");
  assert.match(p.data.homeworkNote, /刷新/);
  assert.equal(requests.length, 0);
});

test("cancel receipt may supply the first valid marker but never exposes identifiers", async t => {
  const { p, connect, capture } = homeworkPage(t);
  connect();
  respond({ ...task, photo_id: undefined });
  p.cancelHomework();
  respond({ ...task, status: "canceled" });
  assert.equal(p.data.homeworkStatus, "canceled");
  for (const value of [task.request_id, task.task_id, task.photo_id]) assert.ok(!JSON.stringify(p.data).includes(value));
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond({ ...task, status: "canceled" });
  assert.equal(p.data.homeworkCheck, "再检查", "retain the first marker for a fresh revision");
  assert.equal(requests.length, 0);
});

for (const [source, fields] of [
  ["answer", { answer_source: "oral" }], ["condition", { oral_condition: true }],
  ["both", { answer_source: "oral", oral_condition: true }],
] as const) {
  for (const status of ["pending", "ready"]) {
    test("photo POST cannot claim oral material: " + source + " " + status, async t => {
      const { p, capture, connect, removed } = homeworkPage(t);
      p.takeHomework();
      await capture();
      connect();
      respond(empty);
      const photo = p.data.homeworkPhoto;
      await p.checkHomework();
      const sent = uploaded(requests[0]);
      assert.equal(requests[0].method, "POST");
      respond({ ...(status === "ready" ? result : task), ...sent, status, ...fields });
      assert.equal(p.data.homeworkStatus, "", "unexpected oral source on photo POST");
      assert.match(p.data.homeworkNote, /刷新/);
      assert.equal(p.data.homeworkPhoto, "");
      assert.ok(removed.includes(photo));
      await p.checkHomework();
      t.mock.timers.tick(4000);
      assert.equal(requests.length, 0);
      p.refreshHomework();
      assert.deepEqual(requests.map(r => r.method), ["GET"]);
      respond({ ...result, task_id: sent.task_id, version: 2, ref: "spoken", ...fields });
      assert.equal(p.data.homeworkStatus, "ready");
      assert.match(p.data.homeworkNote, /你说的|你补充的/);
      assert.equal(p.data.homeworkPhoto, "");
    });
  }
}

test("photo POST after a spoken change cannot carry the old oral answer", async t => {
  const { p, capture, connect } = homeworkPage(t);
  connect();
  respond(spokenUpdate);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond(spokenUpdate);
  await p.checkHomework();
  const sent = uploaded(requests[0]);
  assert.equal(sent.task_id, spokenUpdate.task_id);
  assert.equal(requests[0].header["X-Homework-Base"], spokenUpdate.ref);
  respond({ ...sent, status: "ready", ref: "v3", version: 3, photo_id: "d".repeat(32),
    verdict: "correct", hint: "验算一下", answer_source: "oral" });
  assert.equal(p.data.homeworkStatus, "", "retake POST cannot carry an old oral answer");
  assert.doesNotMatch(p.data.homeworkNote, /说的答案|做对了|验算/);
  assert.equal(p.data.homeworkPhoto, "");
  assert.equal(requests.length, 0);
});

for (const outcome of [
  { status: "ready", verdict: "correct", hint: "验算一下" },
  { status: "retake", verdict: "insufficient", clarification: "请补充数量" },
]) {
  for (const stage of ["upload", "read"]) {
    test("graded receipt rejects damaged photo marker: " + stage + " " + outcome.status, async t => {
      const { p, capture, connect, removed } = homeworkPage(t);
      p.takeHomework();
      await capture();
      connect();
      respond(empty);
      const photo = p.data.homeworkPhoto;
      await p.checkHomework();
      const sent = uploaded(requests[0]);
      if (stage === "read") {
        respond(sent);
        p.refreshHomework();
        assert.equal(requests[0].method, "GET");
      }
      respond({ ...sent, ...outcome, photo_id: null });
      assert.equal(p.data.homeworkStatus, "", "damaged marker accepted a judgment");
      assert.doesNotMatch(p.data.homeworkNote, /做对了|验算|补充数量/);
      assert.match(p.data.homeworkNote, /刷新/);
      assert.equal(p.data.homeworkPhoto, "");
      assert.ok(removed.includes(photo));
      t.mock.timers.tick(5000);
      await p.checkHomework();
      assert.equal(requests.length, 0, "no automatic retry");
      for (const photo_id of ["", 123, "c".repeat(31), "C".repeat(32), "x".repeat(32)]) {
        p.refreshHomework();
        assert.deepEqual(requests.map(r => r.method), ["GET"]);
        respond({ ...sent, ...outcome, photo_id });
        assert.equal(p.data.homeworkStatus, "", "malformed marker accepted a judgment");
      }
      for (const photo_id of [sent.photo_id, undefined]) {
        p.refreshHomework();
        assert.deepEqual(requests.map(r => r.method), ["GET"]);
        respond({ ...sent, ...outcome, photo_id });
        assert.equal(p.data.homeworkStatus, outcome.status, "valid or legacy receipt rejected");
        assert.equal(p.data.homeworkPhoto, "");
      }
    });
  }
}

for (const stage of ["refresh", "invalid ref", "upload conflict"]) {
  test("graded receipt with damaged photo marker cannot revive a revision draft: " + stage, async t => {
    const { p } = await revisionDraft(t);
    const photo = p.data.homeworkPhoto;
    if (stage === "upload conflict") {
      await p.checkHomework();
      respond({}, 409);
    } else changed();
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    respond({ ...result, ref: stage === "invalid ref" ? "!" : result.ref, photo_id: "bad" });
    assert.equal(p.data.homeworkPhoto, photo, "do not discard an unsent photo");
    assert.equal(p.data.homeworkDraft, true);
    assert.equal(p.data.homeworkRetry, false, "do not reuse a conflicting draft");
    assert.equal(p.data.homeworkStatus, "", "damaged marker confirmed the original");
    changed();
    respond(spokenUpdate);
    await p.checkHomework();
    assert.equal(p.data.homeworkPhoto, photo, "voice change discarded a blocked draft");
    assert.equal(p.data.homeworkCheck, "");
    assert.equal(requests.length, 0);
  });
}

test("removing a draft after a damaged graded receipt cannot restore an old judgment", async t => {
  const { p } = await revisionDraft(t);
  changed();
  respond({ ...result, photo_id: null });
  p.removeHomework();
  assert.equal(p.data.homeworkPhoto, "");
  assert.equal(p.data.homeworkStatus, "", "removing a draft restored an unverified judgment");
  assert.doesNotMatch(p.data.homeworkNote, /验算|做对了/);
  assert.equal(requests.length, 0);
});

test("photo POST accepts an explicit false oral condition", async t => {
  const { p, capture, connect } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  await p.checkHomework();
  respond({ ...uploaded(requests[0]), oral_condition: false });
  assert.equal(p.data.homeworkStatus, "pending");
  assert.ok(p.data.homeworkPhoto);
});

test("malformed provenance, invalid results and wrong cancellation or clear replies fail closed", (t) => {
  const { p, connect } = homeworkPage(t);
  connect();
  for (const invalid of [{ answer_source: null }, { oral_condition: "true" }, { hint: "" },
    { ref: "bad\nref" }, { version: 0 }, { verdict: "maybe" }, { status: "empty" }]) {
    respond({ ...result, ...invalid });
    assert.equal(p.data.homeworkStatus, "");
    assert.doesNotMatch(p.data.homeworkNote, /做对|验算/);
    p.refreshHomework();
  }
  respond(task);
  p.cancelHomework();
  respond({ ...task, ref: "other", status: "canceled" });
  assert.equal(p.data.homeworkStatus, "");
  p.refreshHomework();
  respond(result);
  p.clearHomework();
  modal.success({ confirm: true });
  respond(result);
  assert.equal(p.data.homeworkStatus, "");
});

test("hide aborts in-flight work, late events cannot erase new credentials, reconnect only reads", async (t) => {
  const { p, connect, capture, removed } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  await p.checkHomework();
  const old = requests.shift();
  p.onHide();
  listeners.Stop({});
  assert.ok(old.aborted);
  assert.ok(removed.includes("wxfile://preview1.jpg"));
  p.onShow();
  connect(true, "e".repeat(32));
  old.success({ statusCode: 401 });
  old.success({ statusCode: 200, data: uploaded(old) });
  assert.equal(storage.credential, key);
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond(result);
  assert.equal(p.data.homeworkStatus, "ready");
  p.refreshHomework();
  respond(result, 401);
  assert.equal(p.data.calling, false);
  assert.equal(p.data.homeworkStatus, "");
  assert.equal(storage, undefined);
});

test("delayed local file reads cannot cross identity, call or voice changes", async (t) => {
  const { p, connect, capture, fs } = homeworkPage(t);
  const read = fs.readFile;
  for (const mode of ["logout", "replace", "end", "change"]) {
    storage = { device_id: id, credential: key };
    p.api.clear();
    p.onShow();
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    const pending = Promise.withResolvers<any>();
    fs.readFile = pending.resolve;
    const done = p.checkHomework();
    const file = await pending.promise;
    if (mode === "logout") p.api.cookie = "management_family=x";
    if (mode === "replace") storage = { device_id: id, credential: token };
    if (mode === "end") p.endCall();
    if (mode === "change") changed();
    file.success({ data: jpeg() });
    await done;
    assert.ok(requests.every(req => req.method === "GET"), mode);
    if (mode === "change") assert.equal(requests.length, 1);
    p.onHide();
    listeners.Stop({});
    fs.readFile = read;
  }
});

test("losing preview during GET or file preparation prevents sending any bytes", async (t) => {
  const { p, connect, capture, fs } = homeworkPage(t);
  for (const stage of ["query", "read file"]) {
    p.takeHomework();
    await capture();
    connect();
    const failPreview = () => p.homeworkError({ currentTarget: { dataset: { path: p.data.homeworkPhoto } } });
    if (stage === "query") failPreview();
    respond(empty);
    if (stage === "read file") {
      const pending = Promise.withResolvers<any>();
      fs.readFile = pending.resolve;
      const sent = p.checkHomework();
      const file = await pending.promise;
      failPreview();
      file.success({ data: jpeg() });
      await sent;
    }
    await p.checkHomework();
    assert.equal(p.data.homeworkPhoto, "");
    assert.equal(requests.length, 0);
    p.endCall();
    listeners.Stop({});
  }
});

test("first confirmed empty base stays pinned across lost refresh and voice replacement", async (t) => {
  const { p, connect, capture } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  changed();
  requests.shift().fail();
  p.refreshHomework();
  respond(result);
  await p.checkHomework();
  assert.equal(p.data.homeworkCheck, "");
  assert.equal(requests.length, 0);
});

test("a different child or active parent cannot inherit an old camera result or call", async (t) => {
  const { p, shots, connect, removed } = homeworkPage(t);
  p.takeHomework();
  p.onHide();
  const path = "wxfile://old-child.jpg";
  await shots.shift().success({ type: "image", tempFiles: [{ tempFilePath: path }] });
  storage = { device_id: id, credential: token };
  await p.onShow();
  assert.ok(removed.includes(path));
  assert.equal(p.data.homeworkPhoto, "");
  connect();
  respond(result);
  p.api.cookie = "management_family=x";
  await p.onShow();
  assert.ok(socket.done);
  assert.equal(p.data.homeworkStatus, "");
});

for (const reason of ["file", "id", "preview", "changed", "finished", "disconnect"]) {
  test("local photo preparation failure keeps the original check separate: " + reason, async t => {
    const { p, capture, connect, fs } = homeworkPage(t);
    connect();
    respond(task);
    p.retakeHomework();
    listeners.Stop({});
    await capture();
    connect();
    respond(reason === "finished" ? result : task);
    const path = p.data.homeworkPhoto;
    assert.equal(p.data.homeworkCheck, "再检查");
    if (reason === "id") {
      t.mock.timers.tick(2000); // The old poll would be due one second after this attempt.
      t.mock.method(platform, "getRandomValues", ({ fail }: any) => fail());
      await p.checkHomework();
    } else {
      const waiting = Promise.withResolvers<any>();
      fs.readFile = waiting.resolve;
      const preparing = p.checkHomework();
      const file = await waiting.promise;
      if (reason === "preview") p.homeworkError({ currentTarget: { dataset: { path } } });
      if (reason === "changed") { changed(); changed(); }
      t.mock.timers.tick(3000);
      assert.equal(requests.length, 0, "no polling during preparation");
      if (reason === "preview") file.success({ data: jpeg() });
      else file.fail();
      await preparing;
    }
    const laterRead = t.mock.method(fs, "readFile", () => {});
    if (reason === "changed") {
      assert.deepEqual(requests.map(r => r.method), ["GET"], "voice changes refresh immediately");
    } else {
      assert.match(p.data.homeworkNote, /未能准备照片/);
      assert.equal(requests.length, 0);
    }
    if (reason === "disconnect") p.endCall();
    else if (reason === "file") p.removeHomework();
    t.mock.timers.tick(2999);
    if (reason !== "changed") assert.equal(requests.length, 0, "no early read from the old timer");
    t.mock.timers.tick(1);
    if (reason === "finished" || reason === "disconnect") {
      assert.equal(requests.length, 0, "do not poll inactive checks");
      return;
    }
    assert.deepEqual(requests.map(r => r.method), ["GET"], "resume only the original progress read");
    assert.equal(requests[0].url, homeworkUrl);
    assert.equal(requests[0].data, undefined);
    assert.equal(laterRead.mock.callCount(), 0, "poll must not reopen the photo");
    respond(result);
    if (reason === "id" || reason === "changed") {
      assert.equal(p.data.homeworkPhoto, path);
      assert.equal(p.data.homeworkCheck, "再检查");
      assert.doesNotMatch(p.data.homeworkNote, /做对了|验算一下/);
      p.removeHomework();
    }
    assert.equal(p.data.homeworkPhoto, "");
    assert.match(p.data.homeworkNote, /做对了.*照片上的答案/);
    t.mock.timers.tick(6000);
    assert.equal(requests.length, 0);
  });
}

test("no randomness or invalid files fail locally and a change during POST reads once", async (t) => {
  const { p, connect, capture, state } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  const random = platform.getRandomValues;
  const malformed = new Uint8Array(33);
  malformed[0] = 1;
  platform.getRandomValues = ({ success }: any) => success({ randomValues: malformed.buffer });
  await p.checkHomework();
  assert.equal(requests.length, 0);
  platform.getRandomValues = random;
  for (const count of [0, (8 << 20) + 1]) {
    state.input = new ArrayBuffer(count);
    await p.checkHomework();
    assert.equal(requests.length, 0);
  }
  state.input = jpeg();
  await p.checkHomework();
  changed();
  changed();
  assert.deepEqual(requests.map(r => r.method), ["POST"]);
  const current = uploaded(requests[0]);
  respond(current);
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond({ ...result, task_id: current.task_id, oral_condition: true, version: 2, ref: "r2" });
  assert.match(p.data.homeworkNote, /补充的条件和照片上的答案/);
  assert.ok(p.data.homeworkPhoto);
  changed();
  respond(empty);
  assert.equal(p.data.homeworkPhoto, "");
  assert.equal(p.data.homeworkStatus, "empty");
});

test("forbidden and unavailable sessions release private state without forgetting the binding", async (t) => {
  const { p, capture, connect } = homeworkPage(t);
  for (const status of [403, 404]) {
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    await p.checkHomework();
    respond(result, status);
    assert.ok(socket.done);
    assert.equal(p.data.homeworkPhoto, "");
    assert.equal(p.data.homeworkStatus, "");
    assert.equal(storage.credential, key);
    listeners.Stop({});
  }
});

for (const oral_condition of [false, true]) {
  test("blank worksheet distinguishes a missing answer from an unclear photo, condition=" + oral_condition, t => {
    const { p, connect } = homeworkPage(t);
    connect();
    const base = { ...task, oral_condition };
    const source = oral_condition ? "题图和你补充的条件" : "题图";
    respond(base);
    assert.equal(p.data.homeworkNote, "正在检查" + source + "，可以继续聊天。");
    changed();
    respond({ ...base, status: "retake", verdict: "insufficient", clarification: "请拍清右侧。" });
    assert.equal(p.data.homeworkNote, "需要补充信息（" + source + "）\n请拍清右侧。");
    changed();
    respond({ ...base, status: "ready", version: 2, ref: "v2", verdict: "unanswered", hint: "先画几个圈？" });
    assert.equal(p.data.homeworkNote, "作答区是空白，先想一想（" + source + "）\n先画几个圈？");
    changed();
    respond({ ...result, oral_condition, answer_source: "oral", version: 3, ref: "v3" });
    assert.equal(p.data.homeworkNote, "做对了（" + (oral_condition ? "你说的条件和答案" : "你说的答案") + "）\n验算一下");
    assert.equal(requests.length, 0);
  });
}
test("blank worksheet never overrides a reported oral answer", t => {
  const { p, connect } = homeworkPage(t);
  connect();
  respond({ ...result, verdict: "unanswered", answer_source: "oral" });
  assert.match(p.data.homeworkNote, /没查到最新进度/);
  assert.equal(p.data.homeworkStatus, "");
  assert.equal(requests.length, 0);
});

test("spoken recalculation keeps the same photo through pending and ready, without uploading again", async (t) => {
  const { p, capture, connect } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  await p.checkHomework();
  const sent = uploaded(requests[0]);
  respond({ ...result, ...sent, status: "ready" });
  const photo = p.data.homeworkPhoto;
  assert.ok(photo);
  changed();
  const recalculated = { ...task, task_id: sent.task_id, ref: "recalculated", version: 2 };
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond(recalculated);
  assert.equal(p.data.homeworkPhoto, photo);
  t.mock.timers.tick(4000);
  assert.deepEqual(requests.map(r => r.method), ["GET"]);
  respond({ ...result, ...recalculated, status: "ready" });
  assert.equal(p.data.homeworkPhoto, photo);
  assert.match(p.data.homeworkNote, /照片上的答案/);
  assert.equal(requests.length, 0);
});

for (const loss of ["expired", "missing"]) {
  test("voice withdrawal refreshes a finished homework panel once: " + loss, async t => {
    const { p, capture, connect, removed } = homeworkPage(t);
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    const photo = p.data.homeworkPhoto;
    await p.checkHomework();
    const sent = uploaded(requests[0]);
    respond({ ...result, ...sent, status: "ready" });
    assert.match(p.data.homeworkNote, /验算/);
    changed();
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
    respond(loss === "expired" ? empty : { ...sent, status: "failed", photo_id: undefined });
    assert.equal(p.data.homeworkPhoto, "");
    assert.ok(removed.includes(photo));
    assert.doesNotMatch(p.data.homeworkNote, /做对|验算/);
    assert.equal(p.data.homeworkStatus, loss === "expired" ? "empty" : "failed");
    t.mock.timers.tick(6000);
    await p.checkHomework();
    assert.equal(requests.length, 0);
  });
}

test("the same version cannot keep a missing or conflicting photo, even after cancellation", async t => {
  const { p, capture, connect, removed } = homeworkPage(t);
  for (const mode of ["lost", "lost-after-cancel", "marker-after-cancel", "missing-after-cancel", "bad-cancel", "marker", "task", "upload", "invalid"]) {
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    const photo = p.data.homeworkPhoto;
    await p.checkHomework();
    const sent = uploaded(requests[0]);
    const missing = { ...sent, status: "failed", photo_id: undefined };
    if (mode !== "upload") {
      respond(sent);
      if (mode.endsWith("-after-cancel")) {
        p.cancelHomework();
        respond({ ...sent, status: "canceled", photo_id: undefined });
        assert.equal(p.data.homeworkPhoto, photo);
      }
      p.refreshHomework();
      assert.deepEqual(requests.map(r => r.method), ["GET"]);
    }
    if (mode === "missing-after-cancel") respond({ ...sent, status: "canceled", photo_id: undefined });
    else if (mode === "bad-cancel") respond({ ...sent, status: "canceled", photo_id: null });
    else if (mode === "marker-after-cancel") respond({ ...sent, status: "canceled", photo_id: "a".repeat(32) });
    else if (mode === "marker") respond({ ...sent, photo_id: "a".repeat(32) });
    else if (mode === "task") respond({ ...sent, task_id: task.task_id });
    else if (mode === "invalid") respond({ ...sent, photo_id: "invalid" });
    else respond(missing);
    assert.equal(p.data.homeworkPhoto, "", mode);
    assert.ok(removed.includes(photo), mode);
    assert.equal(p.data.homeworkCurrent, true, mode);
    assert.equal(requests.length, 0);
    p.clearHomework();
    modal.success({ confirm: true });
    assert.equal(requests[0].method, "DELETE");
    assert.equal(requests[0].header["X-Homework-Base"], sent.ref);
    respond(empty);
    p.endCall();
    listeners.Stop({});
  }
});

test("failed checks distinguish a retained photo from missing material without retrying", async t => {
  const { p, connect } = homeworkPage(t);
  connect();
  for (const photo_id of [task.photo_id, undefined, "bad", null]) {
    respond({ ...task, status: "failed", photo_id });
    if (photo_id === task.photo_id) {
      assert.match(p.data.homeworkNote, /题图还在.*没有自动重试/);
      assert.doesNotMatch(p.data.homeworkNote, /重新拍/);
    } else {
      assert.match(p.data.homeworkNote, /无法确认题图.*重新拍/);
    }
    t.mock.timers.tick(5000);
    assert.equal(requests.length, 0);
    p.refreshHomework();
    assert.equal(requests[0].method, "GET");
  }
  respond({ ...task, status: "unknown" });
  assert.match(p.data.homeworkNote, /未知.*没有自动重试/);
  assert.equal(requests.length, 0);
});

test("voice retry is offered only for a failed check with a verified photo and explicit support", t => {
  const { p, connect } = homeworkPage(t);
  connect();
  const failed = { ...task, status: "failed", voice_retry: true };
  for (const fields of [{}, { answer_source: "oral" }, { oral_condition: true },
    { answer_source: "oral", oral_condition: true }]) {
    respond({ ...failed, ...fields });
    assert.ok(p.data.homeworkNote.endsWith("可以说“请按刚才的材料再检查一次”。"), "offer voice retry on retained material");
    t.mock.timers.tick(5000);
    assert.equal(requests.length, 0);
    p.refreshHomework();
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
  }
  for (const fields of [{ status: "unknown" }, { photo_id: undefined }, { photo_id: "bad" },
    { voice_retry: false }, { voice_retry: "true" }, { voice_retry: 1 }, { voice_retry: null }]) {
    respond({ ...failed, ...fields });
    assert.doesNotMatch(p.data.homeworkNote, /再检查一次/);
    assert.equal(p.data.homeworkStatus, fields.status ?? "failed");
    p.refreshHomework();
    assert.deepEqual(requests.map(r => r.method), ["GET"]);
  }
  respond(empty);
});

test("unresolved checks identify the current material and only refresh on request", t => {
  const { p, connect } = homeworkPage(t);
  connect();
  for (const [fields, source] of [
    [{}, "题图"],
    [{ oral_condition: true }, "题图和你补充的条件"],
    [{ answer_source: "oral" }, "你说的答案"],
    [{ answer_source: "oral", oral_condition: true }, "你说的条件和答案"],
  ] as const) {
    respond({ ...task, ...fields, status: "unknown" });
    assert.equal(p.data.homeworkNote, "检查结果未知（" + source + "）。没有自动重试。");
    t.mock.timers.tick(5000);
    assert.equal(requests.length, 0);
    p.refreshHomework();
    assert.equal(requests[0].method, "GET");
    respond({ ...task, ...fields, status: "failed" });
    assert.equal(p.data.homeworkNote, "没能完成检查（" + source + "）。题图还在，没有自动重试。");
    t.mock.timers.tick(5000);
    assert.equal(requests.length, 0);
    p.refreshHomework();
    assert.equal(requests[0].method, "GET");
  }
  respond(empty);
});

test("a missing uncanceled original can still be replaced", async t => {
  const { p, connect, capture } = homeworkPage(t);
  connect();
  respond(result);
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  connect();
  respond({ ...task, status: "failed", photo_id: undefined });
  assert.equal(p.data.homeworkCheck, "再检查");
  await p.checkHomework();
  assert.equal(requests[0].header["X-Homework-Base"], task.ref);
});

test("cancel refresh, a failed analysis and a fresh draft preserve the right local picture", async t => {
  const { p, capture, connect, removed } = homeworkPage(t);
  p.takeHomework();
  await capture();
  connect();
  respond(empty);
  const photo = p.data.homeworkPhoto;
  await p.checkHomework();
  const sent = uploaded(requests[0]);
  respond(sent);
  p.cancelHomework();
  respond({ ...sent, status: "canceled", photo_id: undefined });
  p.refreshHomework();
  respond({ ...sent, status: "canceled" });
  assert.equal(p.data.homeworkPhoto, photo);
  assert.ok(!removed.includes(photo));
  p.retakeHomework();
  listeners.Stop({});
  await capture();
  const draft = p.data.homeworkPhoto;
  connect();
  // Missing pixels do not undo the cancellation remembered by the server.
  respond({ ...sent, status: "canceled", photo_id: undefined });
  assert.equal(p.data.homeworkPhoto, draft);
  assert.equal(p.data.homeworkCheck, "再检查");
  assert.equal(requests.length, 0);
  await p.checkHomework();
  const revised = { ...uploaded(requests[0]), version: 2, ref: "v2", photo_id: "e".repeat(32) };
  respond(revised);
  p.refreshHomework();
  respond({ ...revised, status: "failed" });
  assert.equal(p.data.homeworkPhoto, draft);
  assert.ok(!removed.includes(draft));
  assert.equal(requests.length, 0);
});

test("an oral update cannot inherit a previous image without matching task and valid photo identity", async (t) => {
  const { p, capture, connect, removed } = homeworkPage(t);
  const valid = task.photo_id;
  for (const [before, after] of [[valid, "a".repeat(32)], [valid, undefined], [undefined, valid],
    [undefined, undefined], ["C".repeat(32), "C".repeat(32)], ["a", "a"], [valid, valid]]) {
    p.takeHomework();
    await capture();
    connect();
    respond(empty);
    await p.checkHomework();
    const sent = uploaded(requests[0]);
    respond({ ...sent, photo_id: before });
    const photo = p.data.homeworkPhoto;
    assert.ok(photo);
    changed();
    const otherTask = before === valid && after === valid;
    respond({ ...result, task_id: otherTask ? task.task_id : sent.task_id, photo_id: after,
      ref: "updated", version: 2, answer_source: "oral" });
    assert.equal(p.data.homeworkPhoto, "");
    assert.ok(removed.includes(photo));
    p.endCall();
    listeners.Stop({});
  }
});

test("only a live capable call and a successful foreground reminder list can opt in, in either order", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  platform.base64ToArrayBuffer = () => new ArrayBuffer(2);
  t.after(() => delete platform.base64ToArrayBuffer);
  for (const mode of ["list-first", "voice-first", "recovered", "revoked", "late", "unsupported", "numeric", "changed", "suspended"]) {
    const p = page(definition);
    const list = requests.shift();
    assert.ok(list.url.endsWith("/api/tablet/reminders"));
    const response = (r: any, statusCode = 200) => r.success({ statusCode, data: { items: [] } });
    if (mode !== "voice-first" && mode !== "late") {
      response(list, mode === "recovered" ? 503 : mode === "revoked" ? 403 : 200);
      await tick();
    }
    p.startCall();
    requests.shift().success({ statusCode: 200, data: { ticket: token } });
    msg({ type: "ready", input_rate: 16000, output_rate: 24000, packet_samples: 1440,
      reminders: mode === "unsupported" ? undefined : mode === "numeric" ? 1 : true });
    assert.deepEqual(events(), [], "microphone not yet started");
    auth.success();
    listeners.Start();
    if (mode === "changed") storage = { device_id: id, credential: token };
    if (mode === "suspended") p.call.context.state = "suspended";
    const pcm = () => listeners.FrameRecorded({ frameBuffer: new ArrayBuffer(640) });
    pcm();
    if (mode === "late") {
      p.onHide();
      response(list);
      await tick();
      assert.ok(!events().some((e:any) => e.type === "reminder_ready"));
    } else {
      if (mode === "voice-first" || mode === "recovered") {
        assert.deepEqual(events(), []);
        if (mode === "recovered") p.reminders.poll();
        response(mode === "recovered" ? requests.shift() : list);
        await tick();
      }
      const allow = ["voice-first", "list-first", "recovered"].includes(mode);
      const want = allow ? [{ type:"reminder_ready", session_id:session }] : [];
      assert.deepEqual(events(), want, mode);
      assert.equal(p.data.reminderVoice, false);
      if (mode === "list-first") {
        p.reminders.poll();
        response(requests.shift());
        await tick();
        assert.deepEqual(events(), want, "no repeat while acknowledgement pending");
      }
      if (mode === "voice-first") {
        p.reminders.poll();
        response(requests.shift(), 503);
        await tick();
      }
      msg({ type:"status", code:"reminder_ready" });
      if (mode === "voice-first") {
        assert.equal(p.data.reminderVoice, false);
        p.reminders.poll();
        response(requests.shift());
        await tick();
      }
      assert.equal(p.data.reminderVoice, allow);
      if (allow) {
        if (mode === "list-first") {
          assert.equal(typeof socket.sent[0], "string", "negotiate before first microphone packet");
        }
        p.reminders.poll();
        response(requests.shift());
        await tick();
        pcm();
        assert.deepEqual(events(), want, "only one opt-in per call");
        assert.ok(p.data.calling);
        if (mode === "recovered") {
          for (const code of [403, 404, 503]) {
            p.reminders.poll();
            response(requests.shift(), code);
            await tick();
            assert.equal(p.data.reminderVoice, false);
            assert.ok(p.data.calling);
            t.mock.timers.tick(9999);
            assert.equal(requests.length, 0, "retrying too soon");
            t.mock.timers.tick(1);
            const retry = requests.shift();
            assert.ok(retry?.url.endsWith("/api/tablet/reminders"), "foreground retry " + code);
            response(retry);
            await tick();
            assert.equal(p.data.reminderVoice, true);
            assert.deepEqual(events(), want, "retry without a second handshake");
          }
        }
        if (mode === "list-first") {
          p.endCall();
          assert.equal(p.data.reminderVoice, false);
          listeners.Stop({});
          p.startCall();
          requests.shift().success({ statusCode: 200, data: { ticket: token } });
          const next = "e".repeat(32);
          msg({ type: "ready", input_rate: 16000, output_rate: 24000, packet_samples: 1440,
            session_id: next, reminders: true });
          auth.success();
          listeners.Start();
          pcm();
          assert.deepEqual(events(), [{ type: "reminder_ready", session_id: next }]);
        }
      }
      p.onHide();
      assert.equal(p.data.reminderVoice, false);
    }
    listeners.Stop({});
    p.onUnload();
  }
});
