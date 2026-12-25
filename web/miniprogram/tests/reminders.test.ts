import test from "node:test";
import assert from "node:assert/strict";
import { Api, ORIGIN } from "../src/api.ts";
import { VoiceCall } from "../src/pages/study/call.ts";

let definition: any;
(globalThis as any).Page = (d: any) => definition = d;
const useDist = process.env.XIAOMAN_STUDY_DIST === "1";
await import(useDist ? "../dist/pages/study/study.js" : "../src/pages/study/study.ts");

const id = "b".repeat(32), delivery = "c".repeat(32), credential = "a".repeat(64);
const row = (status: string) => ({ id, text: "喝水", zone: "Asia/Shanghai", recipient: "self", due: "2026-12-16T16:10:00.012345Z", status });
const audio = { id, rate: 24000, pcm: "AIAAQA==" };
const tap = { currentTarget: { dataset: { id } } };
const tick = () => new Promise<void>(done => setImmediate(done));

function fixture(t: any) {
  const requests: any[] = [], sources: any[] = [];
  const device = { device_id: "dev_" + "a".repeat(32), credential };
  const platform: any = {
    getStorageSync: () => device.credential ? device : undefined,
    removeStorageSync: () => device.credential = "",
    request(options: any) {
      requests.push(options);
      return { abort: () => options.aborted = true };
    },
    base64ToArrayBuffer: (s: string) => Uint8Array.from(Buffer.from(s, "base64")).buffer,
    contexts: 0,
    createWebAudioContext() {
      platform.contexts++;
      const ctx: any = {
        state: "running", close: async () => {}, destination: {},
        createBuffer(n: number, size: number, rate: number) {
          const data = new Float32Array(size);
          return { n, rate, getChannelData: () => data };
        },
        createBufferSource() {
          const s: any = { ctx, connect() {}, start() { s.started = true; }, stop() { s.stopped = true; s.onended?.(); } };
          sources.push(s);
          return s;
        },
      };
      return ctx;
    },
  };
  (globalThis as any).wx = platform;
  const familyApi = new Api(platform);
  (globalThis as any).getApp = () => ({ familyApi });
  const p: any = { ...definition, data: { ...definition.data }, setData(o: any) { Object.assign(this.data, o); } };
  p.onLoad();
  t.after(() => p.onUnload());
  p.onShow();
  async function reply(path: string, data: any, statusCode = 200) {
    const r = requests.shift();
    assert.equal(r?.url, ORIGIN + "/api/tablet/reminders" + path);
    assert.equal(r.method, path ? "POST" : "GET");
    assert.equal(r.enableCache, false);
    assert.equal(r.header.Authorization, "Bearer " + credential);
    assert.equal(r.data, undefined);
    r.success({ data, statusCode });
    await tick();
    return r.header;
  }
  async function receipt(status: string) {
    const headers = await reply("/receipt", { status });
    assert.equal(headers["X-Reminder-Delivery"], delivery);
    assert.equal(headers["X-Reminder-Receipt"], status);
  }
  async function due() {
    await reply("", { items: [row("due")] });
    await reply("/claim", { ...row("claimed"), delivery_id: delivery });
    await receipt("received");
  }
  return { p, requests, sources, device, reply, receipt, due };
}

test("only natural playback then explicit tap advances a self reminder", async t => {
  const { p, requests, sources, reply, due, receipt } = fixture(t);
  await due();
  const h = await reply("/audio", audio);
  assert.equal(h["X-Reminder-ID"], id);
  assert.equal(h["X-Reminder-Delivery"], delivery);
  const s = sources[0];
  assert.ok(s.started);
  assert.deepEqual([s.buffer.n, s.buffer.rate, ...s.buffer.getChannelData(0)], [1, 24000, -1, .5]);
  assert.match(JSON.stringify(p.data.reminders), /12月17日 00:10/);
  for (const value of [credential, delivery, audio.pcm]) assert.ok(!JSON.stringify(p.data).includes(value));
  p.confirmReminder(tap);
  assert.equal(requests.length, 0);
  const end = s.onended;
  end(); end();
  await receipt("played");
  assert.equal(requests.length, 0);
  assert.equal(p.data.reminders[0].confirm, true);
  p.confirmReminder(tap);
  p.confirmReminder(tap);
  await receipt("confirmed");
  assert.equal(requests.length, 0);
  assert.equal(p.data.reminders[0].confirm, false);
});

test("missed reminders require manual replay and never change playback evidence", async t => {
  const { p, requests, sources, reply } = fixture(t);
  const items = [row("missed")];
  await reply("", { items });
  assert.match(JSON.stringify(p.data.reminders), /错过/);
  assert.equal(requests.length, 0);
  p.replayReminder(tap);
  await reply("", { items });
  const h = await reply("/audio", audio);
  assert.equal(h["X-Reminder-Delivery"], undefined);
  sources[0].onended();
  assert.equal(p.data.reminderBusy, false);
  assert.equal(requests.length, 0);
  assert.equal(p.data.reminders[0].confirm, false);
});

for (const mode of ["hide", "revoked", "replace", "interrupted", "suspended", "late", "malformed", "wrong"]) {
  test("no false played receipt on " + mode, async t => {
    const { p, requests, sources, reply, device, due } = fixture(t);
    await due();
    if (mode === "late") {
      p.onHide();
      assert.ok(requests[0].aborted);
      p.onShow();
      await reply("/audio", audio);
      await reply("", { items: [row("received")] });
    } else {
      await reply("/audio", mode === "malformed" ? { ...audio, pcm: "AQ==" } :
        mode === "wrong" ? { ...audio, id: delivery } : audio);
    }
    if (["late", "malformed", "wrong"].includes(mode)) assert.equal(sources.length, 0);
    else {
      const s = sources[0], end = s.onended;
      if (mode === "hide") p.onHide();
      if (mode === "revoked") { p.reminders.poll(); await reply("", {}, 401); assert.equal(device.credential, ""); }
      if (mode === "replace") device.credential = "d".repeat(64);
      if (mode === "interrupted") p.reminders.interrupt();
      if (mode === "suspended") s.ctx.state = "suspended";
      end();
      if (["hide", "revoked", "interrupted"].includes(mode)) assert.ok(s.stopped);
      if (mode === "interrupted") {
        p.reminders.poll();
        await reply("", { items: [row("received")] });
        assert.equal(sources.length, 1);
      }
      if (["hide", "revoked", "replace"].includes(mode)) assert.deepEqual(p.data.reminders, []);
    }
    assert.equal(requests.length, 0);
  });
}

test("wait for quiet before claiming and before starting delayed audio", async t => {
  const { p, requests, sources, reply, due } = fixture(t);
  p.data.testing = true;
  await reply("", { items: [row("due")] });
  assert.equal(requests.length, 0);
  p.data.testing = false;
  p.reminders.poll();
  await due();
  p.data.testing = true;
  await reply("/audio", audio);
  assert.equal(sources.length, 0);
  assert.equal((globalThis as any).wx.contexts, 0);
  p.data.testing = false;
  p.reminders.poll();
  await reply("", { items: [row("received")] });
  assert.equal(sources.length, 1);
  assert.equal(requests.length, 0);
});

for (const code of ["listening", "thinking"]) {
  test(`microphone activity cannot shorten the reminder wait after ${code}`, t => {
    t.mock.timers.enable({ apis: ["Date"], now: 10000 });
    const call: any = new VoiceCall(() => {}, () => {});
    call.session = id;
    call.microphone = {};
    call.socket = { send() {} };
    call.event({ type: "status", code, session_id: id });
    t.mock.timers.tick(100);
    const loud = new Int16Array(320).fill(3000).buffer;
    call.capture(loud);
    t.mock.timers.tick(899);
    assert.equal(call.reminderQuiet(), false);
    t.mock.timers.tick(1);
    assert.equal(call.reminderQuiet(), true);
    call.capture(loud);
    t.mock.timers.tick(649);
    assert.equal(call.reminderQuiet(), false);
    t.mock.timers.tick(1);
    assert.equal(call.reminderQuiet(), true);
  });
}

test("voice reply preempts reminder and reminder sound is excluded from microphone packets", () => {
  let interrupts = 0;
  const call: any = new VoiceCall(() => {}, () => {}, () => interrupts++);
  const sent: ArrayBuffer[] = [];
  call.socket = { send: ({ data }: any) => sent.push(data) };
  call.session = id;
  call.microphone = {};
  assert.ok(call.reminderQuiet());
  const loud = new Int16Array(320).fill(3000).buffer;
  call.capture(loud);
  assert.ok(!call.reminderQuiet());
  assert.ok(new Uint8Array(sent[0]).slice(4).some(Boolean));
  call.reminderPlaying(true);
  call.capture(loud);
  call.reminderPlaying(false);
  call.capture(loud);
  for (const packet of sent.slice(1)) assert.ok(!new Uint8Array(packet).slice(4).some(Boolean));
  assert.equal(sent.length, 3);
  call.event({ type: "begin", session_id: id, id: 1 });
  assert.equal(interrupts, 1);
});

test("a foreground refresh racing natural completion sends one receipt, reauthorizes after hide", async t => {
  const { p, requests, sources, reply, due, receipt } = fixture(t);
  await due();
  await reply("/audio", audio);
  p.reminders.poll();
  sources[0].onended();
  assert.equal(requests.length, 1);
  await reply("", { items: [row("received")] });
  await receipt("played");
  p.onHide();
  p.onShow();
  p.confirmReminder(tap);
  assert.equal(requests.length, 1);
  await reply("", { items: [row("played")] });
  p.confirmReminder(tap);
  await receipt("confirmed");
});

test("a failed refresh clears stale text, the next valid response clears the error", async t => {
  const { p, reply } = fixture(t);
  await reply("", { items: [row("scheduled")] });
  p.reminders.poll();
  await reply("", {}, 503);
  assert.deepEqual(p.data.reminders, []);
  assert.ok(p.data.reminderNote);
  p.reminders.poll();
  await reply("", { items: [] });
  assert.equal(p.data.reminderNote, "");
});

test("unavailable feature never claims and does not erase the device", async t => {
  const { p, requests, reply, device } = fixture(t);
  await reply("", {}, 403);
  p.reminders.poll();
  assert.equal(requests.length, 0);
  assert.equal(device.credential, credential);
});

test("lost played response restores confirmation only after authorized server evidence", async t => {
  const { p, sources, reply, due, receipt } = fixture(t);
  await due();
  await reply("/audio", audio);
  sources[0].onended();
  await reply("/receipt", {}, 503);
  assert.deepEqual(p.data.reminders, []);
  p.reminders.poll();
  await reply("", { items: [row("played")] });
  assert.equal(p.data.reminders[0].confirm, true);
  p.confirmReminder(tap);
  await receipt("confirmed");
});

test("reminder 401 terminates active mic and aborts study request before hiding controls", async t => {
  const { p, requests, reply } = fixture(t);
  p.startCall();
  const ticket = requests.pop();
  let stopped = false;
  const call = p.call;
  call.microphone = { stop() { stopped = true; } };
  p.homework.open(id);
  const work = requests.pop();
  await reply("", {}, 401);
  assert.ok(stopped);
  assert.ok(work.aborted);
  assert.equal(p.data.calling, false);
  assert.equal(p.data.bound, false);
  ticket.success({ statusCode: 200, data: { ticket: credential } });
  assert.equal(p.data.calling, false);
});

test("study 401 immediately stops playing reminder and clears text", async t => {
  const { p, requests, reply, sources, due } = fixture(t);
  p.startCall();
  requests.pop();
  p.call.session = id;
  p.call.microphone = { stop() {} };
  await due();
  await reply("/audio", audio);
  p.homework.open(id);
  requests.shift().success({ statusCode: 401 });
  assert.ok(sources[0].stopped);
  assert.deepEqual(p.data.reminders, []);
  assert.equal(p.data.calling, false);
  assert.equal(requests.length, 0);
});

function connectVoice(p: any, requests: any[]) {
  const packets: ArrayBuffer[] = [];
  p.startCall();
  requests.pop();
  p.call.session = id;
  p.call.microphone = { stop() {} };
  p.call.socket = { send: ({ data }: any) => packets.push(data), close() {} };
  return packets;
}

test("failed reminder start does not mute live speech or acknowledge playback", async t => {
  const { p, requests, reply, due, sources } = fixture(t);
  t.mock.timers.enable({ apis: ["Date"], now: 10000 });
  const packets = connectVoice(p, requests);
  const wx = (globalThis as any).wx;
  const create = wx.createWebAudioContext;
  wx.createWebAudioContext = () => {
    const ctx = create();
    const source = ctx.createBufferSource;
    ctx.createBufferSource = () => Object.assign(source(), { start() { throw Error("unavailable"); } });
    return ctx;
  };
  await due();
  await reply("/audio", audio);
  assert.equal(sources.length, 1);
  assert.ok(sources[0].stopped);
  assert.equal(requests.length, 0);
  const loud = new Int16Array(320).fill(3000).buffer;
  p.call.capture(loud);
  assert.deepEqual(packets[0].slice(4), loud, "failed start silenced the child");
});

for (const mode of ["interrupt", "busy", "listening", "thinking"]) test("defer interrupted resume before playback: " + mode, async t => {
  const { p, reply, sources, requests, due, receipt } = fixture(t);
  const wx = (globalThis as any).wx;
  const create = wx.createWebAudioContext;
  let resume: Function;
  wx.createWebAudioContext = () => {
    wx.createWebAudioContext = create;
    const ctx = create();
    ctx.state = "suspended";
    ctx.resume = () => new Promise<void>(resolve => { resume = () => { ctx.state = "running"; resolve(); }; });
    return ctx;
  };
  const speaking = mode === "listening" || mode === "thinking";
  const loud = new Int16Array(320).fill(3000).buffer;
  if (speaking) t.mock.timers.enable({ apis: ["Date"], now: 10000 });
  const packets = speaking ? connectVoice(p, requests) : [];
  await due();
  await reply("/audio", audio);
  if (speaking) {
    p.call.event({ type: "status", code: mode, session_id: id });
    p.call.capture(loud);
    assert.deepEqual(packets[0].slice(4), loud, "unstarted reminder silenced the child");
    t.mock.timers.tick(1000);
  } else if (mode === "interrupt") p.reminders.interrupt();
  else {
    p.data.testing = true;
    resume!();
    await tick();
    p.data.testing = false;
  }
  assert.equal(sources.length, 0);
  p.reminders.poll();
  await reply("", { items: [row("received")] });
  assert.equal(sources.length, 1);
  if (mode === "interrupt" || speaking) { resume!(); await tick(); }
  if (speaking) {
    p.call.capture(loud);
    assert.deepEqual(packets[1].slice(4), new ArrayBuffer(640), "reminder leaked into microphone");
  }
  assert.equal(sources.length, 1);
  assert.equal(requests.length, 0);
  sources[0].onended();
  await receipt("played");
  if (speaking) {
    t.mock.timers.tick(249);
    p.call.capture(loud);
    assert.deepEqual(packets[2].slice(4), new ArrayBuffer(640), "reminder tail leaked");
    t.mock.timers.tick(1);
    p.call.capture(loud);
    assert.deepEqual(packets[3].slice(4), loud, "microphone did not resume");
  }
});

test("failed credential deletion cannot keep reminders alive after study 401", async t => {
  const { p, requests, reply, sources, due, device } = fixture(t);
  p.onHide();
  requests.pop();
  device.device_id = "dev_" + "f".repeat(32);
  p.onShow();
  p.startCall();
  requests.pop();
  p.call.session = id;
  p.call.microphone = { stop() {} };
  await due();
  await reply("/audio", audio);
  const end = sources[0].onended;
  (globalThis as any).wx.removeStorageSync = () => { throw Error("busy"); };
  p.homework.open(id);
  requests.shift().success({ statusCode: 401 });
  assert.ok(sources[0].stopped);
  assert.deepEqual(p.data.reminders, []);
  assert.equal(p.data.bound, false);
  end();
  p.onHide();
  p.onShow();
  assert.equal(p.data.bound, false);
  assert.equal(requests.length, 0);
});
